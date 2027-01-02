package driver

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

type deskOption struct {
	ID            string `json:"id,omitempty"`
	Label         string `json:"label"`
	Value         string `json:"value"`
	Recommended   bool   `json:"recommended"`
	Consequence   string `json:"consequence,omitempty"`
	Reversibility string `json:"reversibility,omitempty"`
}

func (o deskOption) matches(s string) bool {
	return s != "" && (s == o.ID || s == o.Label || s == o.Value)
}

const maxDeskRecommendation = 160

func isPlaceholderDefault(v string) bool {
	return strings.EqualFold(strings.TrimSpace(v), "hold pending answer")
}

func shortenRunes(s string, limit int) string {
	s = strings.TrimSpace(s)
	if limit <= 0 || utf8.RuneCountInString(s) <= limit {
		return s
	}
	if limit == 1 {
		return "…"
	}
	cut := limit - 1
	for i := range s {
		if cut == 0 {
			return strings.TrimSpace(s[:i]) + "…"
		}
		cut--
	}
	return s
}

func isPlaceholderOption(v string) bool {
	return isPlaceholderDefault(v) || strings.EqualFold(strings.TrimSpace(v), "not mine")
}

// validateStructuredDesk lists what a decision lacks. Hands-on work is a task,
// not a choice, and its asker cannot supply options for it, so it is exempt. A
// judge escalation that also offers real choices is a mixed request and is not.
func validateStructuredDesk(q types.DeliverRequest, choices []deskOption, rec string) []string {
	ret := strings.TrimSpace(q.Judged.ReturnOption)
	var realChoices []deskOption
	for _, o := range choices {
		label := strings.TrimSpace(o.Label)
		if label == "" || isPlaceholderOption(label) || (ret != "" && strings.EqualFold(label, ret)) {
			continue
		}
		realChoices = append(realChoices, o)
	}
	if q.Judged.CannotExecute && (len(realChoices) < 2 || q.Judged.JudgeOutcome != types.OutcomeEscalate) {
		return nil
	}
	var missing []string
	checklist := len(q.Envelope.Items) >= 2
	if checklist {
		// Each item is a choice of its own, and carries its own recommendation.
	} else if len(realChoices) < 2 {
		missing = append(missing, "include at least 2 concrete clickable options (each with a one-line consequence)")
	} else {
		for _, o := range realChoices {
			if strings.TrimSpace(o.Consequence) == "" {
				missing = append(missing, "include a one-line consequence for each option")
				break
			}
		}
	}
	trimmedRec := strings.TrimSpace(rec)
	if trimmedRec == "" && !checklist || utf8.RuneCountInString(trimmedRec) > maxDeskRecommendation {
		missing = append(missing, "keep recommendation concise (1 sentence, <= 160 characters)")
	}
	return missing
}

func deskOptions(q types.DeliverRequest) ([]deskOption, string, error) {
	e := q.Envelope
	rec := strings.TrimSpace(cmp.Or(e.Recommendation, option(e.Evidence, "recommendation")))
	choices := []deskOption{}
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v != "" && !slices.ContainsFunc(choices, func(o deskOption) bool { return o.matches(v) }) {
			choices = append(choices, deskOption{Label: v, Value: v})
		}
	}
	if raw, ok := e.Evidence["options"]; ok {
		var parsed []deskOption
		data, err := json.Marshal(raw)
		if err != nil || json.Unmarshal(data, &parsed) != nil || parsed == nil {
			return nil, "", types.ErrRejected
		}
		for _, o := range parsed {
			label := strings.TrimSpace(o.Label)
			if label == "" || isPlaceholderDefault(label) {
				continue
			}
			o.Label = label
			if strings.TrimSpace(o.Value) == "" {
				o.Value = label
			}
			if slices.ContainsFunc(choices, func(c deskOption) bool { return c.matches(o.Label) || c.matches(o.Value) }) {
				continue
			}
			choices = append(choices, o)
			if o.Recommended && rec == "" {
				rec = cmp.Or(o.Label, o.Value, o.ID)
			}
		}
	} else if alts := evidenceValues[string](e.Evidence, "alternatives"); len(alts) > 0 {
		for _, v := range alts {
			add(v)
		}
		if !isPlaceholderDefault(e.Default) {
			add(e.Default)
		}
	} else if len(q.Judged.Options) > 0 {
		for _, o := range q.Judged.Options {
			label := strings.TrimSpace(o.Label)
			if label == "" || isPlaceholderDefault(label) {
				continue
			}
			val := cmp.Or(strings.TrimSpace(o.Value), label)
			if slices.ContainsFunc(choices, func(c deskOption) bool { return c.matches(label) || c.matches(val) }) {
				continue
			}
			id := strings.TrimSpace(o.ID)
			if id != "" && slices.ContainsFunc(choices, func(c deskOption) bool { return c.ID == id }) {
				id = ""
			}
			choices = append(choices, deskOption{
				ID:            id,
				Label:         label,
				Value:         val,
				Recommended:   o.Recommended,
				Consequence:   strings.TrimSpace(o.Consequence),
				Reversibility: strings.TrimSpace(o.Reversibility),
			})
			if o.Recommended && rec == "" {
				rec = cmp.Or(label, val, id)
			}
		}
	} else if !isPlaceholderDefault(e.Default) {
		add(e.Default)
	}
	if !q.Notification {
		add(q.Judged.ReturnOption)
	}
	rec = cmp.Or(rec, strings.TrimSpace(q.Judged.Recommendation))
	for i, o := range choices {
		if o.matches(rec) {
			choices[i].Recommended = true
		}
	}
	return choices, rec, nil
}

type evidenceItem struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// Keep retries byte-stable even when the caller used a map. Facts beyond
// Desk's twelve slots remain visible in the body.
func deskEvidence(ev map[string]any) ([]evidenceItem, string) {
	facts := []evidenceItem{}
	var overflow []string
	for _, k := range slices.Sorted(maps.Keys(ev)) {
		switch k {
		case "recommendation", "recommendation_why", "why", "subject_ref", "subject_key", "external_ref", "situation", "impact", "details", "body", "options", "alternatives", "review_links", "supports_replies", "if_no_answer", "proposed_default":
			continue
		}
		v, ok := ev[k].(string)
		if !ok {
			data, err := json.Marshal(ev[k])
			if err != nil || ev[k] == nil {
				continue
			}
			v = string(data)
		}
		if strings.TrimSpace(v) == "" {
			continue
		}
		if len(facts) >= 12 || len(v) > 512 {
			overflow = append(overflow, k+": "+v)
			continue
		}
		facts = append(facts, evidenceItem{k, v})
	}
	return facts, strings.Join(overflow, "\n")
}
