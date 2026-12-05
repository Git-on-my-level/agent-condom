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
	Now        time.Time
	Envelope   types.Envelope
	Analysis   policy.Analysis
	Classes    []policy.Class
	Thresholds []policy.MoneyThreshold
	Precedents []types.Precedent
}

// RenderPrompt renders the default or project template. Only active,
// applicable precedents are exposed to the template.
func RenderPrompt(prompt string, e types.Envelope, a policy.Analysis, p policy.Policy, now time.Time, precedents []types.Precedent) (string, error) {
	tmpl, err := promptTemplate(prompt)
	if err != nil {
		return "", err
	}
	data := PromptData{
		Now:        now.UTC(),
		Envelope:   judgeEnvelope(e),
		Analysis:   a,
		Classes:    p.Classes(),
		Thresholds: p.Thresholds(),
		Precedents: activePrecedents(precedents, e.Project, a.Classes, now),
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

func activePrecedents(precedents []types.Precedent, project string, classes []string, now time.Time) []types.Precedent {
	active := make([]types.Precedent, 0, len(precedents))
	seen := make(map[string]bool)
	for _, rule := range precedents {
		if !rule.Active || rule.Project != project || rule.ID == "" || seen[rule.ID] ||
			strings.TrimSpace(rule.RuleText) == "" || rule.CreatedAt.After(now) ||
			rule.ExpiresAt != nil && !rule.ExpiresAt.After(now) {
			continue
		}
		if len(rule.Classes) > 0 && !slices.ContainsFunc(rule.Classes, func(class string) bool {
			return slices.Contains(classes, class)
		}) {
			continue
		}
		active = append(active, rule)
		seen[rule.ID] = true
	}
	return active
}
