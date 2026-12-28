package judge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"text/template"
	"time"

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
		Precedents:      activePrecedents(precedents, e.Project, a.Classes, now),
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
	return e
}

// maxPrecedents bounds the precedents shown to the judge, newest first.
const maxPrecedents = 50

// activePrecedents keeps the project's live precedents. Class scopes are
// shown to the judge, which decides whether a precedent applies; class
// hints no longer filter them out.
func activePrecedents(precedents []types.Precedent, project string, _ []string, now time.Time) []types.Precedent {
	active := make([]types.Precedent, 0, len(precedents))
	seen := make(map[string]bool)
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
	if len(active) > maxPrecedents {
		slices.SortStableFunc(active, func(a, b types.Precedent) int { return b.CreatedAt.Compare(a.CreatedAt) })
		active = active[:maxPrecedents]
	}
	return active
}
