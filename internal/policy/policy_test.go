package policy_test

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/policy"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

var now = time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)

func load(t *testing.T, project config.ProjectConfig) policy.Policy {
	t.Helper()
	p, err := policy.Load(project)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestJudgeDecidesOverKeywordsClaimsAndPrerequisites(t *testing.T) {
	p := load(t, config.ProjectConfig{Extends: "builtin:swe-ops"})
	deadline := now.Add(10 * time.Minute)
	// Words that used to trip regex floors and prerequisite bounces.
	e := types.Envelope{
		Question:       "Open the billing console, rotate the API key, and drop the legacy_events table; $900 one-time",
		Default:        "hold",
		Deadline:       &deadline,
		ClassesClaimed: []string{"access", "deletion"},
	}
	a := policy.Analyze(e, p, now)
	if !slices.Equal(a.Classes, []string{"spend", "deletion", "access"}) || len(a.Missing) != 0 {
		t.Fatalf("hints = %+v", a)
	}
	j := policy.Normalize(e, &types.JudgeOutput{Outcome: types.OutcomeAutoAnswer, Decision: "Proceed."}, a, types.OutcomeEscalate, false)
	if j.Outcome != types.OutcomeAutoAnswer || j.Guard != "" || len(j.Classes) != 0 || j.Decision != "Proceed." {
		t.Fatalf("judge auto_answer was overridden: %+v", j)
	}
	j = policy.Normalize(e, &types.JudgeOutput{Outcome: types.OutcomeEscalate, Classes: []string{"access", "unknown"}}, a, types.OutcomeAutoAnswer, false)
	if j.Outcome != types.OutcomeEscalate || !slices.Equal(j.Classes, []string{"access"}) {
		t.Fatalf("judge escalation was not kept: %+v", j)
	}
	// An escalation that names no class is still the judge's call.
	j = policy.Normalize(types.Envelope{Question: "merge or wait?"}, &types.JudgeOutput{Outcome: types.OutcomeEscalate}, a, types.OutcomeAutoAnswer, false)
	if j.Outcome != types.OutcomeEscalate {
		t.Fatalf("classless escalation downgraded: %+v", j)
	}
}

func TestIndependentApprovalCannotBeAutoAnsweredOrBounced(t *testing.T) {
	p := load(t, config.ProjectConfig{Extends: "builtin:swe-ops"})
	e := types.Envelope{Question: "Publish the sample?", ApprovalRequirement: "The task requires separate human review of this sample."}
	for _, raw := range []*types.JudgeOutput{
		nil,
		{Outcome: types.OutcomeAutoAnswer, Decision: "Already authorized."},
		{Outcome: types.OutcomeBounce, Missing: []string{"a detail"}},
	} {
		j := policy.Normalize(e, raw, policy.Analyze(e, p, now), types.OutcomeAutoAnswer, false)
		if j.Outcome != types.OutcomeEscalate || j.Urgency != types.UrgencyBlocking || j.Source != types.SourceRules || j.Decision != "" {
			t.Fatalf("mandatory human decision changed: %+v", j)
		}
	}
}

func TestDeterministicPhysics(t *testing.T) {
	p := load(t, config.ProjectConfig{Extends: "builtin:swe-ops"})
	const (
		auto     = types.OutcomeAutoAnswer
		bounce   = types.OutcomeBounce
		escalate = types.OutcomeEscalate
	)
	routine := "choose the test runner"
	for _, tc := range []struct {
		name, question, kind string
		p0, skip, soon       bool
		raw                  *types.JudgeOutput
		final, want          types.Outcome
		urgency              types.Urgency
	}{
		{"valid bounce", routine, "", false, false, false, &types.JudgeOutput{Outcome: bounce, Missing: []string{"which runner"}}, escalate, bounce, types.UrgencyAsync},
		{"bounce without missing", routine, "", false, false, false, &types.JudgeOutput{Outcome: bounce}, auto, escalate, types.UrgencyAsync},
		{"bounce on a gate", routine, "human_gate", false, false, false, &types.JudgeOutput{Outcome: bounce, Missing: []string{"x"}}, auto, escalate, types.UrgencyAsync},
		{"P0 bounce", routine, "", true, false, false, &types.JudgeOutput{Outcome: bounce, Missing: []string{"x"}}, auto, escalate, types.UrgencyBlocking},
		{"P0 signal", "production is down: restart?", "", false, false, false, &types.JudgeOutput{Outcome: auto}, auto, auto, types.UrgencyBlocking},
		{"blocking now", routine, "", false, false, false, &types.JudgeOutput{Outcome: escalate, BlockingNow: true}, auto, escalate, types.UrgencyBlocking},
		{"invalid output falls back", routine, "", false, false, false, &types.JudgeOutput{Outcome: "maybe"}, auto, auto, types.UrgencyAsync},
		{"fallback escalate", routine, "", false, false, false, nil, escalate, escalate, types.UrgencyAsync},
		{"hold includes class hints", "spend $900 one-time", "", false, false, false, nil, types.OutcomeHold, types.OutcomeHold, types.UrgencyAsync},
		{"P0 bypasses hold", routine, "", true, false, false, nil, types.OutcomeHold, escalate, types.UrgencyBlocking},
		{"fallback on a hint fails closed", "spend $900 one-time", "", false, false, false, nil, auto, escalate, types.UrgencyAsync},
		{"fallback on P0 fails closed", routine, "", true, false, false, nil, auto, escalate, types.UrgencyBlocking},
		{"fallback bounce on a gate", routine, "human_gate", false, false, false, nil, bounce, escalate, types.UrgencyAsync},
		{"fallback hold near deadline", routine, "", false, false, true, nil, escalate, escalate, types.UrgencyBlocking},
		{"route skips judging", routine, "", false, true, false, &types.JudgeOutput{Outcome: auto}, auto, escalate, types.UrgencyBlocking},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := types.Envelope{Question: tc.question, Kind: tc.kind, P0: tc.p0, Default: "hold the change"}
			if tc.soon {
				deadline := now.Add(time.Hour)
				e.Deadline = &deadline
			}
			j := policy.Normalize(e, tc.raw, policy.Analyze(e, p, now), tc.final, tc.skip)
			if j.Outcome != tc.want || j.Urgency != tc.urgency {
				t.Fatalf("got %s/%s, want %s/%s: %+v", j.Outcome, j.Urgency, tc.want, tc.urgency, j)
			}
		})
	}
}

func TestSWEPackHints(t *testing.T) {
	p := load(t, config.ProjectConfig{Extends: "builtin:swe-ops"})
	for _, tc := range []struct {
		question, kind string
		want           []string
	}{
		{"add a node pool at $60/day", "", []string{"spend"}},
		{"costs $40 per day", "", []string{}},
		{"approve the screen", "ui_approval", []string{"user_visible"}},
		{"grant IAM, email all customers, delete the backups", "", []string{}},
	} {
		if got := policy.Analyze(types.Envelope{Question: tc.question, Kind: tc.kind}, p, now).Classes; !slices.Equal(got, tc.want) {
			t.Errorf("%q hints %q, want %q", tc.question, got, tc.want)
		}
	}
	var names []string
	for _, class := range p.Classes() {
		names = append(names, class.Name)
	}
	if want := []string{"spend", "deletion", "access", "customer_comms", "user_visible", "human_only"}; !slices.Equal(names, want) {
		t.Fatalf("classes = %q", names)
	}
}

// Configs written for the regex floor still load; detect, requires and
// prereq tables become advisory hints and requirement text for the judge.
func TestLegacyDetectorsAndPrerequisitesAreAdvisory(t *testing.T) {
	var project config.ProjectConfig
	_, err := toml.Decode(`
extends = "builtin:homelab"
blocking_window_min = 30

[spend]
one_time = 250

[class.sudo_system]
enabled = false

[class.offsite]
description = "Copies data off site"
detect = [
  { type = "regex", any = ["remote vault"] },
  { type = "field_present", field = "replica" },
]
requires = ["confirmation"]

[prereq.confirmation]
field = "confirmation"
text_regex = "verified restore"
message = "a verified restore"
`, &project)
	if err != nil {
		t.Fatal(err)
	}
	p := load(t, project)
	e := types.Envelope{Question: "sudo copy to the remote vault; $251 one-time", Default: "wait"}
	a := policy.Analyze(e, p, now)
	if !slices.Equal(a.Classes, []string{"purchase", "offsite"}) || len(a.Missing) != 0 {
		t.Fatalf("unexpected hints: %+v", a)
	}
	j := policy.Normalize(e, &types.JudgeOutput{Outcome: types.OutcomeAutoAnswer}, a, types.OutcomeEscalate, false)
	if j.Outcome != types.OutcomeAutoAnswer || len(j.Missing) != 0 {
		t.Fatalf("legacy prerequisite was enforced: %+v", j)
	}
	var offsite policy.Class
	for _, class := range p.Classes() {
		if class.Name == "offsite" {
			offsite = class
		}
	}
	if !reflect.DeepEqual(offsite.Requirements, []string{"a verified restore"}) {
		t.Fatalf("requirements = %+v", offsite)
	}
	if thresholds := p.Thresholds(); len(thresholds) != 1 || *thresholds[0].OneTime != 250 {
		t.Fatalf("unexpected thresholds: %+v", thresholds)
	}
}

// A config written against the retired swe-ops prerequisites still compiles.
func TestRetiredSWEPrerequisitesCompile(t *testing.T) {
	var project config.ProjectConfig
	_, err := toml.Decode(`
extends = "builtin:swe-ops"

[class.access]
requires = ["recommendation", "direct_refs", "command", "deny_test"]

[class.user_visible]
requires = ["recommendation", "deny_test", "renders"]
`, &project)
	if err != nil {
		t.Fatal(err)
	}
	p := load(t, project)
	for _, class := range p.Classes() {
		if len(class.Requirements) != 0 {
			t.Fatalf("retired prerequisite produced a requirement: %+v", class)
		}
	}
}

func TestMinimalAndPolicyValidation(t *testing.T) {
	p := load(t, config.ProjectConfig{Extends: "builtin:minimal"})
	e := types.Envelope{Question: "delete database; rotate credentials; $501 one-time"}
	if got := policy.Analyze(e, p, now).Classes; !slices.Equal(got, []string{"destructive", "credentials", "spend"}) {
		t.Fatalf("minimal classes: %q", got)
	}
	for _, project := range []config.ProjectConfig{
		{Extends: "builtin:missing"},
		{Classes: map[string]config.ClassConfig{"test": {Detect: []config.Detector{{Type: "regex", Any: []string{"["}}}}}},
		{Classes: map[string]config.ClassConfig{"test": {Detect: []config.Detector{{Type: "unknown"}}}}},
	} {
		if _, err := policy.Load(project); err == nil {
			t.Errorf("invalid policy accepted: %+v", project)
		}
	}
}

func TestNormalizeJudgeOptions(t *testing.T) {
	p := load(t, config.ProjectConfig{Extends: "builtin:swe-ops"})
	e := types.Envelope{Question: "Approve the trial screen redesign?"}
	raw := &types.JudgeOutput{
		Outcome:   types.OutcomeEscalate,
		Reasoning: "User-visible change.",
		Options: []types.DecisionOption{
			{Label: "  "},
			{Label: "Hold pending answer"},
			{ID: "dup", Label: "Approve\nredesign", Recommended: true, Consequence: "Publishes PR"},
			{ID: "dup", Label: "Approve redesign"},
			{ID: "dup", Label: "Keep in draft", Recommended: true, Consequence: "No change"},
		},
	}
	j := policy.Normalize(e, raw, policy.Analyze(e, p, now), types.OutcomeEscalate, false)
	if len(j.Options) != 2 {
		t.Fatalf("expected 2 normalized options, got %+v", j.Options)
	}
	if j.Options[0].Label != "Approve redesign" || j.Options[0].Value != "Approve redesign" || j.Options[0].ID != "dup" || !j.Options[0].Recommended || j.Options[0].Consequence != "Publishes PR" {
		t.Fatalf("unexpected first option: %+v", j.Options[0])
	}
	if j.Options[1].Label != "Keep in draft" || j.Options[1].ID != "" || j.Options[1].Recommended {
		t.Fatalf("unexpected second option: %+v", j.Options[1])
	}
	auto := policy.Normalize(e, &types.JudgeOutput{
		Outcome:  types.OutcomeAutoAnswer,
		Decision: "Proceed",
		Options:  []types.DecisionOption{{Label: "Approve"}},
	}, policy.Analyze(e, p, now), types.OutcomeEscalate, false)
	if len(auto.Options) != 0 {
		t.Fatalf("auto_answer should not carry options: %+v", auto.Options)
	}
}

func TestCannotExecuteNeverAutoAnswers(t *testing.T) {
	const (
		auto     = types.OutcomeAutoAnswer
		chore    = types.OutcomeChore
		escalate = types.OutcomeEscalate
	)
	off, on := false, true
	pack := config.ProjectConfig{Extends: "builtin:swe-ops"}
	disabled := config.ProjectConfig{Extends: "builtin:swe-ops", Classes: map[string]config.ClassConfig{"human_only": {Enabled: &off}}}
	optedOut := config.ProjectConfig{Extends: "builtin:swe-ops", Classes: map[string]config.ClassConfig{"human_only": {CannotExecute: &off}}}
	custom := config.ProjectConfig{Classes: map[string]config.ClassConfig{"field_work": {CannotExecute: &on}}}
	hinted := types.Envelope{Question: "Run the diagnostic?", ClassesClaimed: []string{"human_only"}}
	ask := types.Envelope{Question: "Run the diagnostic?"}
	for _, tc := range []struct {
		name    string
		project config.ProjectConfig
		env     types.Envelope
		raw     types.JudgeOutput
		want    types.Outcome
		flagged bool
		urgency types.Urgency
	}{
		{"flag", pack, ask, types.JudgeOutput{Outcome: auto, CannotExecute: true}, chore, true, types.UrgencyAsync},
		{"flag and P0", pack, types.Envelope{Question: "Run it?", P0: true}, types.JudgeOutput{Outcome: auto, CannotExecute: true}, escalate, true, types.UrgencyBlocking},
		{"flag and P0 text", pack, types.Envelope{Question: "SEV1: run it?"}, types.JudgeOutput{Outcome: auto, CannotExecute: true}, escalate, true, types.UrgencyBlocking},
		{"flag and blocking", pack, ask, types.JudgeOutput{Outcome: auto, CannotExecute: true, BlockingNow: true}, escalate, true, types.UrgencyBlocking},
		{"flag on a gate", pack, types.Envelope{Question: "Run it?", Kind: "human_gate"}, types.JudgeOutput{Outcome: auto, CannotExecute: true}, escalate, true, types.UrgencyAsync},
		{"judge reports the class", pack, ask, types.JudgeOutput{Outcome: auto, Classes: []string{"human_only"}}, chore, true, types.UrgencyAsync},
		{"custom class", custom, ask, types.JudgeOutput{Outcome: auto, Classes: []string{"field_work"}}, chore, true, types.UrgencyAsync},
		{"hint never overrides", pack, hinted, types.JudgeOutput{Outcome: auto}, auto, false, types.UrgencyAsync},
		{"disabled class", disabled, ask, types.JudgeOutput{Outcome: auto, Classes: []string{"human_only"}}, auto, false, types.UrgencyAsync},
		{"class opted out", optedOut, ask, types.JudgeOutput{Outcome: auto, Classes: []string{"human_only"}}, auto, false, types.UrgencyAsync},
		{"other class", pack, ask, types.JudgeOutput{Outcome: auto, Classes: []string{"access"}}, auto, false, types.UrgencyAsync},
		{"mixed stays escalated", pack, ask, types.JudgeOutput{Outcome: escalate, CannotExecute: true}, escalate, true, types.UrgencyAsync},
		{"chore implies the flag", pack, ask, types.JudgeOutput{Outcome: chore}, chore, true, types.UrgencyAsync},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := load(t, tc.project)
			tc.raw.Decision = "Run it yourself."
			tc.raw.Recommendation = "Run `tool doctor`."
			tc.raw.Options = []types.DecisionOption{{Label: "Run now"}, {Label: "Run later"}}
			j := policy.Normalize(tc.env, &tc.raw, policy.Analyze(tc.env, p, now), auto, false)
			if j.Outcome != tc.want || j.CannotExecute != tc.flagged || j.Urgency != tc.urgency || j.JudgeOutcome != tc.raw.Outcome {
				t.Fatalf("judged = %+v", j)
			}
			if j.Recommendation != tc.raw.Recommendation || j.Topic == "" {
				t.Fatalf("lost steps or topic: %+v", j)
			}
			if guarded := tc.raw.Outcome == auto && tc.want != auto; guarded != (j.Override() != "") ||
				guarded && (j.Decision != "" || len(j.Options) != 2) {
				t.Fatalf("guard receipt = %+v", j)
			}
		})
	}
}
