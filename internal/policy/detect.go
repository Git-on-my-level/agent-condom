package policy

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

type detector struct {
	kind, field, requestedKind string
	any, exempt, except, added []*regexp.Regexp
	text                       *regexp.Regexp
	recurring, once            *float64
}

func compileDetector(rule detectorDefinition) (detector, error) {
	d := detector{kind: rule.Type, field: rule.Field, requestedKind: rule.Kind}
	d.recurring, d.once = cloneLimit(rule.RecurringPerDay), cloneLimit(rule.OneTime)
	switch rule.Type {
	case "money_threshold":
		if d.recurring == nil && d.once == nil {
			return detector{}, fmt.Errorf("money_threshold requires at least one limit")
		}
		for _, limit := range []*float64{d.recurring, d.once} {
			if limit != nil && (*limit < 0 || math.IsNaN(*limit) || math.IsInf(*limit, 0)) {
				return detector{}, fmt.Errorf("money thresholds must be finite and nonnegative")
			}
		}
	case "regex":
	case "field_present", "field_matches":
		if d.field == "" {
			return detector{}, fmt.Errorf("%s requires a field", rule.Type)
		}
		if rule.Type == "field_matches" && rule.TextRegex == "" && len(rule.Any) == 0 {
			return detector{}, fmt.Errorf("field_matches requires text_regex or any")
		}
	case "kind_is":
		if d.requestedKind == "" {
			return detector{}, fmt.Errorf("kind_is requires a kind")
		}
	default:
		return detector{}, fmt.Errorf("unknown detector type %q", rule.Type)
	}
	var err error
	if d.any, err = compileRegexes(rule.Any); err != nil {
		return detector{}, err
	}
	if d.exempt, err = compileRegexes(rule.Exempt); err != nil {
		return detector{}, err
	}
	if d.except, err = compileRegexes(rule.ExemptUnless); err != nil {
		return detector{}, err
	}
	if d.added, err = compileRegexes(rule.addedExempt); err != nil {
		return detector{}, err
	}
	if d.text, err = optionalRegex(rule.TextRegex); err != nil {
		return detector{}, err
	}
	return d, nil
}

func (d detector) matches(e types.Envelope, text string) bool {
	switch d.kind {
	case "money_threshold":
		daily, once := spendAmounts(text)
		return d.recurring != nil && daily > *d.recurring || d.once != nil && once > *d.once
	case "kind_is":
		return e.EffectiveKind() == d.requestedKind
	case "field_present", "field_matches":
		value, exists := fieldValue(e, d.field)
		if exists {
			if !present(value) {
				return false
			}
			if d.kind == "field_present" {
				return true
			}
			text = evidenceText(value)
		}
		if d.text == nil && len(d.any) == 0 {
			return false
		}
		return matches(d.text, text) || matchesAny(d.any, text)
	case "regex":
		return (len(d.any) == 0 || matchesAny(d.any, text)) &&
			(!matchesAny(d.exempt, text) || matchesAny(d.except, text)) &&
			!matchesAny(d.added, text)
	}
	return false
}

func fieldValue(e types.Envelope, field string) (any, bool) {
	if value, exists := e.Evidence[field]; exists {
		return value, true
	}
	switch field {
	case "recommendation":
		if present(e.Recommendation) {
			return e.Recommendation, true
		}
	case "links":
		if e.Subject != nil && present(e.Subject.URL) {
			return e.Subject.URL, true
		}
	}
	return nil, false
}

func present(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(v) != ""
	case bool:
		return v
	}
	switch v := reflect.ValueOf(value); v.Kind() {
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			if present(v.Index(i).Interface()) {
				return true
			}
		}
		return false
	case reflect.Map:
		return v.Len() > 0
	case reflect.Pointer:
		return !v.IsNil() && present(v.Elem().Interface())
	default:
		return true
	}
}

func evidenceText(value any) string {
	if value, ok := value.(string); ok {
		return value
	}
	if values, ok := value.([]any); ok {
		parts := make([]string, 0, len(values))
		for _, item := range values {
			parts = append(parts, evidenceText(item))
		}
		return strings.Join(parts, "\n")
	}
	if values, ok := value.([]string); ok {
		return strings.Join(values, "\n")
	}
	data, _ := json.Marshal(value)
	return string(data)
}

func optionalRegex(pattern string) (*regexp.Regexp, error) {
	if pattern == "" {
		return nil, nil
	}
	return regexp.Compile(pattern)
}

func compileRegexes(patterns []string) ([]*regexp.Regexp, error) {
	compiled := make([]*regexp.Regexp, 0, len(patterns))
	for _, pattern := range patterns {
		re, err := regexp.Compile(pattern)
		if err != nil {
			return nil, err
		}
		compiled = append(compiled, re)
	}
	return compiled, nil
}

func matches(re *regexp.Regexp, text string) bool {
	return re != nil && re.MatchString(text)
}

func matchesAny(patterns []*regexp.Regexp, text string) bool {
	return slices.ContainsFunc(patterns, func(re *regexp.Regexp) bool { return re.MatchString(text) })
}

var money = regexp.MustCompile(`\$\s?(\d[\d,]*(?:\.\d+)?)(?:\s*([kKmM]))?\b`)
var periodBoundary = regexp.MustCompile(`[.\n;$]`)
var periods = []struct {
	pattern *regexp.Regexp
	perDay  float64
}{
	{period(`hr|hours?`, `hourly`), 24},
	{period(`d|days?`, `daily`), 1},
	{period(`wk|weeks?`, `weekly`), 1.0 / 7},
	{period(`mo|months?`, `monthly`), 1.0 / 30},
	{period(`yr|years?`, `yearly|annually`), 1.0 / 365},
}

func period(unit, adverb string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(?:/\s*|per\s+|an?\s+|each\s+)(?:` + unit + `)\b|\b(?:` + adverb + `)\b`)
}

func spendAmounts(text string) (daily, once float64) {
	for _, match := range money.FindAllStringSubmatchIndex(text, -1) {
		value, err := strconv.ParseFloat(strings.ReplaceAll(text[match[2]:match[3]], ",", ""), 64)
		if err != nil && !math.IsInf(value, 1) {
			continue
		}
		if match[4] >= 0 {
			switch strings.ToLower(text[match[4]:match[5]]) {
			case "k":
				value *= 1e3
			case "m":
				value *= 1e6
			}
		}
		after := text[match[1]:]
		if end := periodBoundary.FindStringIndex(after); end != nil {
			after = after[:end[0]]
		}
		if len(after) > 28 {
			after = after[:28]
		}
		rate := 0.0
		for _, period := range periods {
			if period.pattern.MatchString(after) {
				rate = period.perDay
				break
			}
		}
		if rate > 0 {
			daily = max(daily, value*rate)
		} else {
			once = max(once, value)
		}
	}
	return daily, once
}
