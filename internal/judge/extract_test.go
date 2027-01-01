package judge

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func TestExtractDecisionEdgeCases(t *testing.T) {
	t.Run("ignores broken braces before valid decision", func(t *testing.T) {
		out := `Inspecting {broken json} [also broken -> {"outcome":"escalate","reasoning":"needs human"}`
		got, raw, err := ExtractDecision(out)
		if err != nil || got.Outcome != types.OutcomeEscalate || !json.Valid(raw) {
			t.Fatalf("ExtractDecision = %+v, %q, %v", got, raw, err)
		}
	})

	t.Run("does not descend into decision free-text JSON examples", func(t *testing.T) {
		out := `{"outcome":"auto_answer","decision":"Example payload: {\"outcome\":\"escalate\"}"}`
		got, _, err := ExtractDecision(out)
		if err != nil || got.Outcome != types.OutcomeAutoAnswer {
			t.Fatalf("ExtractDecision = %+v, %v", got, err)
		}
	})

	t.Run("tolerates incompatible optional field type when outcome is valid", func(t *testing.T) {
		out := `{"outcome":"auto_answer","decision":"Proceed","blocking_now":"yes"}`
		got, _, err := ExtractDecision(out)
		if err != nil || got.Outcome != types.OutcomeAutoAnswer || got.Decision != "Proceed" {
			t.Fatalf("ExtractDecision = %+v, %v", got, err)
		}
	})

	t.Run("rejects null or unknown outcome", func(t *testing.T) {
		for _, out := range []string{`{"outcome":null}`, `{"outcome":"approve"}`, `{"outcome":123}`, ``} {
			if _, _, err := ExtractDecision(out); err == nil {
				t.Errorf("ExtractDecision(%q) unexpectedly succeeded", out)
			}
		}
	})

	t.Run("caps deep wrapper recursion without stack overflow", func(t *testing.T) {
		wrapped := `{"outcome":"escalate"}`
		for range maxWrapperDepth + 5 {
			wrapped = `{"nested":` + wrapped + `}`
		}
		if _, _, err := ExtractDecision(wrapped); err == nil {
			t.Fatal("expected depth-capped wrapper to return errNoDecision")
		}
	})

	t.Run("walk ignores empty RawMessage safely", func(t *testing.T) {
		called := false
		walk(nil, 0, func(json.RawMessage) bool {
			called = true
			return false
		})
		if called {
			t.Fatal("visit called for empty value")
		}
	})

	t.Run("killGroup ignores non-positive pid safely", func(t *testing.T) {
		if err := killGroup(0); err != nil {
			t.Fatalf("killGroup(0) = %v", err)
		}
		if err := killGroup(-1); err != nil {
			t.Fatalf("killGroup(-1) = %v", err)
		}
	})

	t.Run("last valid decision wins in source order", func(t *testing.T) {
		out := `[{"outcome":"bounce","reasoning":"first"},{"outcome":"escalate","reasoning":"second"}]`
		got, _, err := ExtractDecision(out)
		if err != nil || got.Outcome != types.OutcomeEscalate || got.Reasoning != "second" {
			t.Fatalf("ExtractDecision = %+v, %v", got, err)
		}
	})

	t.Run("parses judge options as objects or bare strings", func(t *testing.T) {
		out := `{"outcome":"escalate","reasoning":"needs call","options":[{"label":"Approve redesign","recommended":true,"consequence":"Publishes PR"},{"label":"Keep in draft"},"Request changes"]}`
		got, _, err := ExtractDecision(out)
		if err != nil || got.Outcome != types.OutcomeEscalate || len(got.Options) != 3 {
			t.Fatalf("ExtractDecision = %+v, %v", got, err)
		}
		if got.Options[0].Label != "Approve redesign" || !got.Options[0].Recommended || got.Options[0].Consequence != "Publishes PR" ||
			got.Options[1].Label != "Keep in draft" || got.Options[2].Label != "Request changes" {
			t.Fatalf("unexpected options: %+v", got.Options)
		}
	})

	t.Run("ValidatePrompt rejects bad template syntax", func(t *testing.T) {
		if err := ValidatePrompt("{{.Envelope.Question"); err == nil || !strings.Contains(err.Error(), "parse judge prompt") {
			t.Fatalf("ValidatePrompt = %v", err)
		}
		if err := ValidatePrompt("{{json .Envelope}}"); err != nil {
			t.Fatalf("ValidatePrompt valid = %v", err)
		}
	})
}
