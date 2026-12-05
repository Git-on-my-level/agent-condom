package policy

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

// Analysis is the deterministic floor supplied to the judge and guard matrix.
type Analysis struct {
	Classes      []string `json:"classes"`
	Missing      []string `json:"missing"`
	BlockingSure bool     `json:"blocking_sure"`
	DeadlineSoon bool     `json:"deadline_soon"`
	DefaultHolds bool     `json:"default_holds"`
	P0           bool     `json:"p0"`

	enabled map[string]bool
}

type prerequisite struct {
	field, message                string
	text, when, reject, defaultIs *regexp.Regexp
}

func compilePrerequisite(name string, rule prereqDefinition) (prerequisite, error) {
	p := prerequisite{field: rule.Field, message: rule.Message}
	if p.field == "" && rule.TextRegex == "" {
		return p, fmt.Errorf("requires a field or text_regex")
	}
	if p.message == "" {
		p.message = name
	}
	var err error
	if p.text, err = optionalRegex(rule.TextRegex); err != nil {
		return p, err
	}
	if p.when, err = optionalRegex(rule.WhenRegex); err != nil {
		return p, err
	}
	if p.reject, err = optionalRegex(rule.RejectRegex); err != nil {
		return p, err
	}
	if p.defaultIs, err = optionalRegex(rule.DefaultRegex); err != nil {
		return p, err
	}
	return p, nil
}

func (p prerequisite) satisfied(e types.Envelope, text string) bool {
	if p.when != nil && !matches(p.when, text) {
		return true
	}
	if matches(p.reject, text) {
		return false
	}
	if value, exists := fieldValue(e, p.field); exists {
		if !present(value) || matches(p.reject, evidenceText(value)) {
			return false
		}
		// Conditional text requirements also verify the structured value.
		return p.when == nil || p.text == nil || matches(p.text, evidenceText(value))
	}
	return matches(p.text, text) || matches(p.defaultIs, e.Default)
}

// Analyze applies enabled detectors, adds enabled claimed classes, and
// checks each applicable prerequisite once.
func Analyze(e types.Envelope, p Policy, now time.Time) Analysis {
	text := strings.Join([]string{e.Question, e.Default, e.Recommendation}, " ")
	p0 := e.P0 || matches(p.p0, text)
	decision := e.EffectiveKind() == types.DefaultKind
	sure := p0 || slices.Contains(p.blockingKinds, e.EffectiveKind())
	a := Analysis{
		Classes:      []string{},
		Missing:      []string{},
		P0:           p0,
		BlockingSure: sure,
		DeadlineSoon: sure || e.Deadline != nil && e.Deadline.Sub(now) <= p.window,
		DefaultHolds: decision && matches(p.hold, e.Default),
		enabled:      p.enabled,
	}
	checked := make(map[string]bool)
	for _, class := range p.classes {
		if !slices.Contains(e.ClassesClaimed, class.Name) &&
			!slices.ContainsFunc(class.detectors, func(d detector) bool { return d.matches(e, text) }) {
			continue
		}
		a.Classes = append(a.Classes, class.Name)
		if !decision || p0 {
			continue
		}
		for _, name := range class.requires {
			if !checked[name] {
				checked[name] = true
				if rule := p.prereqs[name]; !rule.satisfied(e, text) {
					a.Missing = append(a.Missing, rule.message)
				}
			}
		}
	}
	return a
}
