package policy

import (
	"math"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func TestFieldPresentAndFieldMatchesDetectors(t *testing.T) {
	cfg := config.Config{
		Projects: map[string]config.ProjectConfig{
			"app": {
				Classes: map[string]config.ClassConfig{
					"has_links": {
						Detect: []config.Detector{{Type: "field_present", Field: "links"}},
					},
					"has_rec": {
						Detect: []config.Detector{{Type: "field_present", Field: "recommendation"}},
					},
					"prod_target": {
						Detect: []config.Detector{{Type: "field_matches", Field: "targets", Any: []string{`(?i)\bprod\b`}}},
					},
					"fallback_text": {
						Detect: []config.Detector{{Type: "field_present", Field: "rollback", TextRegex: `(?i)rollback`}},
					},
				},
			},
		},
	}
	p, err := LoadProject(cfg, "app")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	// Subject URL satisfies field "links", Recommendation satisfies "recommendation",
	// slice/map/pointer evidence values are traversed by present() and evidenceText().
	ptrVal := "prod-cluster"
	env := types.Envelope{
		Project:        "app",
		Question:       "Ship release? Includes rollback plan.",
		Recommendation: "Proceed after canary",
		Subject:        &types.Subject{URL: "https://github.com/org/repo/pull/1"},
		Evidence: map[string]any{
			"targets": []any{"staging", &ptrVal},
		},
	}
	a := Analyze(env, p, now)
	for _, want := range []string{"has_links", "has_rec", "prod_target", "fallback_text"} {
		found := false
		for _, got := range a.Classes {
			if got == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("expected class %q in %v", want, a.Classes)
		}
	}

	// Present checks false/empty/nil values must not match.
	var nilPtr *string
	empty := types.Envelope{
		Project:  "app",
		Question: "Routine question",
		Evidence: map[string]any{
			"links":    []any{"   ", false, nil, nilPtr},
			"targets":  map[string]any{},
			"rollback": "",
		},
	}
	aEmpty := Analyze(empty, p, now)
	if len(aEmpty.Classes) != 0 {
		t.Fatalf("empty/falsy fields matched classes: %v", aEmpty.Classes)
	}

	// Non-empty map / string slice evidenceText serialization.
	structured := types.Envelope{
		Project:  "app",
		Question: "Check target",
		Evidence: map[string]any{
			"targets": []string{"dev", "prod"},
		},
	}
	if aStruct := Analyze(structured, p, now); len(aStruct.Classes) != 1 || aStruct.Classes[0] != "prod_target" {
		t.Fatalf("string slice field_matches = %v", aStruct.Classes)
	}
	mapped := types.Envelope{
		Project:  "app",
		Question: "Check target",
		Evidence: map[string]any{
			"targets": map[string]any{"env": "prod"},
		},
	}
	if aMap := Analyze(mapped, p, now); len(aMap.Classes) != 1 || aMap.Classes[0] != "prod_target" {
		t.Fatalf("map field_matches = %v", aMap.Classes)
	}
}

func TestLoadProjectAndCompileDetectorValidation(t *testing.T) {
	if _, err := LoadProject(config.Config{}, "missing"); err == nil {
		t.Fatal("expected unknown project error")
	}
	nan := math.NaN()
	neg := -1.0
	for _, tc := range []struct {
		name string
		det  config.Detector
	}{
		{"money_threshold no limits", config.Detector{Type: "money_threshold"}},
		{"money_threshold NaN", config.Detector{Type: "money_threshold", OneTime: &nan}},
		{"money_threshold negative", config.Detector{Type: "money_threshold", RecurringPerDay: &neg}},
		{"field_present no field", config.Detector{Type: "field_present"}},
		{"field_matches no pattern", config.Detector{Type: "field_matches", Field: "x"}},
		{"kind_is no kind", config.Detector{Type: "kind_is"}},
		{"unknown type", config.Detector{Type: "bogus"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := compileDetector(detectorDefinition{Detector: tc.det})
			if err == nil {
				t.Fatalf("expected compile error for %+v", tc.det)
			}
		})
	}
}

func TestSpendAmountsPeriodsAndMultipliers(t *testing.T) {
	daily, once := spendAmounts("Provision $2.5/hr GPU and $1.2k setup fee; $300/month backup.")
	if daily < 59.9 || daily > 60.1 {
		t.Fatalf("daily = %v, want ~60", daily)
	}
	if once != 1200 {
		t.Fatalf("once = %v, want 1200", once)
	}
	daily2, once2 := spendAmounts("Annual plan $3650/yr plus $2M one-time buyout")
	if daily2 < 9.9 || daily2 > 10.1 || once2 != 2e6 {
		t.Fatalf("daily2=%v once2=%v", daily2, once2)
	}
}

func TestRegexExemptAndPrereqTextRegexValidation(t *testing.T) {
	cfg := config.Config{
		Classes: map[string]config.ClassConfig{
			"deploy": {
				Detect: []config.Detector{{Type: "regex", Any: []string{`(?i)\bdeploy\b`}, Exempt: []string{`(?i)\bpreview\b`}}},
			},
		},
		Projects: map[string]config.ProjectConfig{
			"app": {
				Classes: map[string]config.ClassConfig{
					"deploy": {
						Detect: []config.Detector{{Type: "regex", Exempt: []string{`(?i)\bstaging\b`}}},
					},
				},
			},
		},
	}
	p, err := LoadProject(cfg, "app")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	if got := Analyze(types.Envelope{Project: "app", Question: "Deploy to prod"}, p, now).Classes; len(got) != 1 || got[0] != "deploy" {
		t.Fatalf("prod deploy classes = %v", got)
	}
	for _, q := range []string{"Deploy preview environment", "Deploy to staging"} {
		if got := Analyze(types.Envelope{Project: "app", Question: q}, p, now).Classes; len(got) != 0 {
			t.Fatalf("exempt %q matched classes = %v", q, got)
		}
	}

	bad := config.Config{
		Projects: map[string]config.ProjectConfig{
			"app": {Prereqs: map[string]config.PrereqConfig{"bad": {TextRegex: "["}}},
		},
	}
	if _, err := LoadProject(bad, "app"); err == nil {
		t.Fatal("expected invalid prereq text_regex to fail LoadProject")
	}
}
