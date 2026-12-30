// Package judge runs the configured fallback chain and replays stored decisions.
package judge

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

var errNoDecision = errors.New("judge returned no valid decision object")

// ExtractDecision returns the last valid decision and its original JSON.
// Prose, fenced JSON, and result objects wrapping JSON in a string are accepted.
func ExtractDecision(stdout string) (types.JudgeOutput, json.RawMessage, error) {
	var result types.JudgeOutput
	var raw json.RawMessage
	scan(stdout, 0, func(candidate json.RawMessage) bool {
		var output types.JudgeOutput
		wire := struct {
			*types.JudgeOutput
			Outcome json.RawMessage `json:"outcome"`
		}{JudgeOutput: &output}
		// The JSON object is already valid. An incompatible optional
		// property can be ignored as long as the outcome itself is valid.
		_ = json.Unmarshal(candidate, &wire)
		if json.Unmarshal(wire.Outcome, &output.Outcome) != nil {
			return false
		}
		switch output.Outcome {
		case types.OutcomeAutoAnswer, types.OutcomeBounce, types.OutcomeEscalate, types.OutcomeChore:
			result, raw = output, candidate
			return true
		}
		return false
	})
	if raw == nil {
		return result, nil, errNoDecision
	}
	return result, raw, nil
}

const maxWrapperDepth = 64

func scan(text string, depth int, visit func(json.RawMessage) bool) {
	if depth >= maxWrapperDepth {
		return
	}
	for i := strings.IndexAny(text, "{["); i >= 0; i = strings.IndexAny(text, "{[") {
		text = text[i:]
		dec := json.NewDecoder(strings.NewReader(text))
		var value json.RawMessage
		if dec.Decode(&value) != nil {
			text = text[1:]
			continue
		}
		walk(value, depth, visit)
		text = text[dec.InputOffset():]
	}
}

// Walk in source order so competing decisions in a wrapper have a stable
// winner regardless of map iteration order.
func walk(value json.RawMessage, depth int, visit func(json.RawMessage) bool) {
	if depth >= maxWrapperDepth || len(value) == 0 {
		return
	}
	switch value[0] {
	case '"':
		var nested string
		if json.Unmarshal(value, &nested) == nil && strings.Contains(nested, `"outcome"`) {
			scan(nested, depth+1, visit)
		}
	case '{', '[':
		// A decision is complete. JSON examples in its free-text fields
		// cannot become independent decisions.
		if value[0] == '{' && visit(value) {
			return
		}
		dec := json.NewDecoder(bytes.NewReader(value))
		if _, err := dec.Token(); err != nil {
			return
		}
		for dec.More() {
			if value[0] == '{' {
				if _, err := dec.Token(); err != nil {
					return
				}
			}
			var child json.RawMessage
			if dec.Decode(&child) != nil {
				return
			}
			walk(child, depth+1, visit)
		}
	}
}
