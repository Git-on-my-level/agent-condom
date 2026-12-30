package driver

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"strings"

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
		data, err := json.Marshal(raw)
		if err != nil || json.Unmarshal(data, &choices) != nil || choices == nil {
			return nil, "", types.ErrRejected
		}
		for _, o := range choices {
			if o.Recommended && rec == "" {
				rec = cmp.Or(o.Label, o.Value, o.ID)
			}
		}
	} else {
		for _, v := range evidenceValues[string](e.Evidence, "alternatives") {
			add(v)
		}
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
