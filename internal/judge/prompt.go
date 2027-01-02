package judge

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"text/template"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Git-on-my-level/agent-condom/internal/policy"
	"github.com/Git-on-my-level/agent-condom/internal/types"
	"github.com/Git-on-my-level/agent-condom/packs"
)

// PromptData is available to project-supplied Go text templates.
type PromptData struct {
	Now             time.Time
	Envelope        types.Envelope
	Analysis        policy.Analysis
	Classes         []policy.Class
	Thresholds      []policy.MoneyThreshold
	Precedents      []types.Precedent
	PrecedentsError string
}

// RenderPrompt renders the default or project template. Only active,
// applicable precedents are exposed to the template.
func RenderPrompt(prompt string, e types.Envelope, a policy.Analysis, p policy.Policy, now time.Time, precedents []types.Precedent) (string, error) {
	return RenderPromptWithError(prompt, e, a, p, now, precedents, "")
}

// RenderPromptWithError renders the prompt and exposes any external precedent
// lookup error so the judge never treats a failed lookup as "no precedent".
func RenderPromptWithError(prompt string, e types.Envelope, a policy.Analysis, p policy.Policy, now time.Time, precedents []types.Precedent, precedentsErr string) (string, error) {
	tmpl, err := promptTemplate(prompt)
	if err != nil {
		return "", err
	}
	data := PromptData{
		Now:             now.UTC(),
		Envelope:        judgeEnvelope(e),
		Analysis:        a,
		Classes:         p.Classes(),
		Thresholds:      p.Thresholds(),
		Precedents:      selectPrecedents(e, a.Classes, now, precedents, nil),
		PrecedentsError: strings.TrimSpace(precedentsErr),
	}
	var out bytes.Buffer
	if err := tmpl.Execute(&out, data); err != nil {
		return "", fmt.Errorf("render judge prompt: %w", err)
	}
	return out.String(), nil
}

// ValidatePrompt checks the configured prompt and its template functions.
func ValidatePrompt(prompt string) error {
	_, err := promptTemplate(prompt)
	return err
}

func promptTemplate(prompt string) (*template.Template, error) {
	if prompt == "" {
		prompt = packs.DefaultJudgePrompt()
	}
	tmpl, err := template.New("judge").Funcs(template.FuncMap{
		"json": func(value any) (string, error) {
			data, err := json.Marshal(value)
			return string(data), err
		},
	}).Option("missingkey=error").Parse(prompt)
	if err != nil {
		return nil, fmt.Errorf("parse judge prompt: %w", err)
	}
	return tmpl, nil
}

// Callback and routing details are used after judgment and can contain
// credentials or private surface handles.
func judgeEnvelope(e types.Envelope) types.Envelope {
	e.Callback = nil
	e.PreferredHandle = ""
	// Visuals can dwarf the prompt. Tell the judge that the human sees more.
	if n := len(e.Visuals); n > 0 {
		e.Visuals = []json.RawMessage{json.RawMessage(fmt.Sprintf(`{"omitted":"%d visual(s) shown only to the human"}`, n))}
	}
	return e
}

const (
	maxPrecedents = 50
	standingFloor = 15
)

// A single slice from RenderPrompt has no source metadata. The chain passes
// static and newest-first SQLite rules separately so they can share a floor.
func selectPrecedents(e types.Envelope, classes []string, now time.Time, external, standing []types.Precedent) []types.Precedent {
	seen := make(map[string]bool)
	external = activePrecedents(external, e.Project, now, seen)
	standing = activePrecedents(standing, e.Project, now, seen)
	if len(external)+len(standing) <= maxPrecedents {
		return append(external, standing...)
	}

	ask := e.Question + "\n" + e.Recommendation + "\n" + e.SubjectKey
	if e.Subject != nil {
		ask += "\n" + e.Subject.Key
	}
	citations := strings.ToLower(ask + "\n" + e.Default + "\n" + evidenceText(e.Evidence))
	query := tokens(ask + "\n" + strings.Join(classes, " "))

	// Explicit citations take precedence even over the floor. Count cited
	// standing rules toward it, and keep source order for equal scores.
	selected := make([]types.Precedent, 0, maxPrecedents)
	type match struct {
		rule  *types.Precedent
		score int
	}
	rank := func(rules []types.Precedent) []match {
		remaining := make([]match, 0, len(rules))
		for i := range rules {
			rule := &rules[i]
			if mentionsID(citations, strings.ToLower(rule.ID)) {
				if len(selected) < maxPrecedents {
					selected = append(selected, *rule)
				}
				continue
			}
			remaining = append(remaining, match{rule, relevance(*rule, query, classes)})
		}
		slices.SortStableFunc(remaining, func(a, b match) int { return cmp.Compare(b.score, a.score) })
		return remaining
	}
	rankedExternal := rank(external)
	rankedStanding := rank(standing)
	citedStanding := len(standing) - len(rankedStanding)
	reserve := min(len(rankedStanding), max(0, standingFloor-citedStanding))
	for _, tier := range [][]match{rankedStanding[:reserve], rankedExternal, rankedStanding[reserve:]} {
		for _, m := range tier {
			if len(selected) == maxPrecedents {
				return selected
			}
			selected = append(selected, *m.rule)
		}
	}
	return selected
}

// Only string values in evidence can cite a rule. Object keys, callback
// credentials and routing handles never influence selection.
func evidenceText(evidence map[string]any) string {
	var text strings.Builder
	var visit func(any)
	visit = func(value any) {
		switch v := value.(type) {
		case string:
			text.WriteString(v)
			text.WriteByte('\n')
		case map[string]any:
			for _, child := range v {
				visit(child)
			}
		case []any:
			for _, child := range v {
				visit(child)
			}
		case []string:
			for _, child := range v {
				visit(child)
			}
		}
	}
	visit(evidence)
	return text.String()
}

// Match whole identifiers so a reference to R-120 does not also pin R-1.
func mentionsID(text, id string) bool {
	for {
		before, after, found := strings.Cut(text, id)
		if !found {
			return false
		}
		left, _ := utf8.DecodeLastRuneInString(before)
		right, _ := utf8.DecodeRuneInString(after)
		if !tokenChar(left) && left != '_' && !tokenChar(right) && right != '_' {
			return true
		}
		text = after
	}
}

func tokenChar(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-'
}

func tokens(text string) map[string]bool {
	words := make(map[string]bool)
	for _, word := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !tokenChar(r) }) {
		if utf8.RuneCountInString(word) < 3 {
			continue
		}
		switch word {
		case "and", "are", "can", "for", "from", "has", "have", "how", "our", "should", "that", "the", "this", "was", "what", "when", "will", "with", "would", "you":
			continue
		}
		words[word] = true
	}
	return words
}

func relevance(rule types.Precedent, query map[string]bool, classes []string) int {
	score := 0
	for word := range tokens(rule.RuleText + " " + rule.Words + " " + rule.Question + " " + rule.Condition) {
		if query[word] {
			score++
		}
	}
	for _, class := range rule.Classes {
		if slices.ContainsFunc(classes, func(c string) bool { return strings.EqualFold(c, class) }) {
			score += 2
			break
		}
	}
	return score
}

func activePrecedents(precedents []types.Precedent, project string, now time.Time, seen map[string]bool) []types.Precedent {
	active := make([]types.Precedent, 0, len(precedents))
	for _, rule := range precedents {
		hasText := strings.TrimSpace(rule.RuleText) != "" || strings.TrimSpace(rule.Words) != ""
		if !rule.Active || rule.Project != project || rule.ID == "" || seen[rule.ID] ||
			!hasText || rule.CreatedAt.After(now) ||
			rule.ExpiresAt != nil && !rule.ExpiresAt.After(now) {
			continue
		}
		// Local escalation-derived precedents keep the raw ask question in SQLite
		// and on_precedent_cmd for provenance, but omit it from unrelated prompts
		// when an explicit RuleText already summarizes the standing rule.
		if rule.SourceEscalationID != "" && strings.TrimSpace(rule.RuleText) != "" {
			rule.Question = ""
			rule.Options = nil
		}
		active = append(active, rule)
		seen[rule.ID] = true
	}
	return active
}
