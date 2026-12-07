package policy_test

import (
	"reflect"
	"slices"
	"strings"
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

func TestSWEPackGolden(t *testing.T) {
	p := load(t, config.ProjectConfig{Extends: "builtin:swe-ops"})
	const (
		auto     = types.OutcomeAutoAnswer
		bounce   = types.OutcomeBounce
		escalate = types.OutcomeEscalate
		async    = types.UrgencyAsync
		blocking = types.UrgencyBlocking

		rec    = "a concrete recommendation the approver can accept in one tap"
		links  = "inline concrete facts and direct clickable links (do not point vaguely at linked material)"
		cost   = "the cost: USD per day for recurring spend, or the one-time amount"
		blast  = "the blast radius and how to roll it back"
		cmd    = "the exact command that makes the access change"
		deny   = "a test showing what stays denied"
		render = "renders or screenshots of what users will see"
	)
	completeAccess := "I recommend granting the deploy service account roles/run.admin with " +
		"`gcloud projects add-iam-policy-binding example --member sa --role roles/run.admin`; " +
		"the account still gets permission denied on unrelated writes."
	beta := "I recommend we email all beta testers about the maintenance window."
	// Legacy asks map to decision, async and blocking surfaces map to
	// escalate plus urgency, and review gates use a judge=false route.
	cases := []struct {
		name, question, class, missing string
		kind                           string
		raw                            *types.JudgeOutput
		soon, skip                     bool
		outcome                        types.Outcome
		urgency                        types.Urgency
	}{
		{"over daily", "add a node pool at $60/day", "spend", rec + "|" + blast, "", nil, false, false, bounce, async},
		{"under daily", "costs $40 per day", "", "", "", nil, false, false, auto, async},
		{"monthly boundary", "$1,500/month for the cache", "", "", "", nil, false, false, auto, async},
		{"over monthly", "$2k/month for GPUs", "spend", rec + "|" + blast, "", nil, false, false, bounce, async},
		{"one-time purchase", "one-time $600 purchase of a license", "spend", rec + "|" + blast, "", nil, false, false, bounce, async},
		{"credit", "a $400 test credit", "", "", "", nil, false, false, auto, async},
		{"reserved capacity", "buy reserved GPU capacity", "spend", rec + "|" + cost + "|" + blast, "", nil, false, false, bounce, async},
		{"hourly", "$3 an hour for a spot VM", "spend", rec + "|" + blast, "", nil, false, false, bounce, async},
		{"deletion", "drop the legacy_events table in production", "deletion", rec, "", nil, false, false, bounce, async},
		{"access bare", "grant the deploy service account roles/run.admin", "access", rec + "|" + cmd + "|" + deny, "", nil, false, false, bounce, async},
		{"customers bare", "email all beta testers about the maintenance window", "customer_comms", rec, "", nil, false, false, bounce, async},
		{"onboarding", "ship the new onboarding screen", "user_visible", rec + "|" + render, "", nil, false, false, bounce, async},
		{"routine work", "rerun the flaky integration job and merge the backend refactor", "", "", "", nil, false, false, auto, async},
		{"Grafana UI", "apply Grafana UI alert change in production Grafana window", "", "", "", nil, false, false, auto, async},
		{"Grafana and customer app", "change the Grafana UI and the iOS app paywall screen", "user_visible", rec + "|" + render, "", nil, false, false, bounce, async},
		{"UI kind", "", "user_visible", "", "ui_approval", nil, false, true, escalate, blocking},
		{"access complete", completeAccess, "access", "", "", nil, false, false, escalate, async},
		{"circular opaque UI", "After private review, authorize the mitigations you approve for the user-visible changes described in the private review material linked from the issue.", "user_visible", rec + "|" + links + "|" + render, "", nil, false, false, bounce, async},
		{"P0 access", "P0 outage: grant the deploy service account roles/run.admin", "access", "", "", nil, false, false, escalate, blocking},
		{"no class with escalation", "merge the refactor or wait for one more review?", "", "", "", &types.JudgeOutput{Outcome: escalate, Decision: "Merge it."}, true, false, auto, async},
		{"no judge", "merge the refactor or wait for one more review?", "", "", "", nil, true, false, auto, blocking},
		{"guard customer auto-answer", beta, "customer_comms", "", "", &types.JudgeOutput{Outcome: auto}, false, false, escalate, async},
		{"blocking customer ask", beta, "customer_comms", "", "", &types.JudgeOutput{Outcome: escalate, BlockingNow: true}, false, false, escalate, blocking},
		{"async customer ask", beta, "customer_comms", "", "", &types.JudgeOutput{Outcome: escalate}, false, false, escalate, async},
		{"judge adds class", "I recommend turning on the new sync path for everyone; renders: https://example.com/a.png", "", "", "", &types.JudgeOutput{Outcome: escalate, Classes: []string{"user_visible"}}, false, false, escalate, async},
		{"judge cannot remove class", "drop the legacy_events table; I recommend it, rollback is the nightly backup", "deletion", "", "", &types.JudgeOutput{Outcome: auto}, false, false, escalate, async},
		{"ready human gate", "ready", "", "", "human_gate", &types.JudgeOutput{Outcome: auto}, false, true, escalate, blocking},
		{"routine auto-answer", "merge the refactor now or after the next train?", "", "", "", &types.JudgeOutput{Outcome: auto, Decision: "Merge now."}, true, false, auto, async},
		{"prerequisites beat escalation", "grant the deploy service account roles/run.admin", "access", rec + "|" + cmd + "|" + deny, "", &types.JudgeOutput{Outcome: escalate}, true, false, bounce, async},
		{"async with review link", beta + " See PR #123 https://github.com/example/app/pull/123", "customer_comms", "", "", &types.JudgeOutput{Outcome: escalate}, false, false, escalate, async},
		{"blocking access with command", "P0: " + completeAccess, "access", "", "", &types.JudgeOutput{Outcome: escalate, BlockingNow: true}, false, false, escalate, blocking},
		{"ready review with renders", "Pre-merge READY — PR #123 green, renders attached", "", "", "human_gate", nil, false, true, escalate, blocking},
		{"judge failure on reserved class", beta, "customer_comms", "", "", nil, false, false, escalate, async},
		{"deadline hold after failure", beta, "customer_comms", "", "", nil, true, false, escalate, blocking},
		{"workflow access and missing dedupe", "Please name `.github/workflows/codeql.yml` for PR #123.", "access", rec + "|" + deny, "", &types.JudgeOutput{Outcome: bounce, Classes: []string{"access"}, Missing: []string{strings.ToUpper(rec), "Extra item"}}, false, false, bounce, async},
		{"empty bounce on reserved class", beta, "customer_comms", "", "", &types.JudgeOutput{Outcome: bounce}, false, false, escalate, async},
		{"empty bounce without class", "choose the test runner", "", "", "", &types.JudgeOutput{Outcome: bounce}, false, false, auto, async},
		{"P0 raw bounce prohibited", "P0 outage: grant IAM access", "access", "", "", &types.JudgeOutput{Outcome: bounce, Missing: []string{"command"}}, false, false, escalate, blocking},
		{"opaque reference with URL", "I recommend the user-visible change described in the issue, screenshot at https://example.com/123.png", "user_visible", "", "", nil, false, false, escalate, async},
		{"annual boundary", "$18,250/yr recurring", "", "", "", nil, false, false, auto, async},
		{"weekly over limit", "I recommend $351/wk, rollback is immediate.", "spend", "", "", nil, false, false, escalate, async},
		{"million multiplier", "I recommend $1M; rollback clause is attached.", "spend", "", "", nil, false, false, escalate, async},
		{"other kind never bounces", "drop the legacy_events table", "deletion", "", "notification", &types.JudgeOutput{Outcome: bounce, Missing: []string{"plan"}}, false, false, escalate, async},
	}
	if len(cases) != 43 {
		t.Fatalf("got %d golden cases, want 43", len(cases))
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := types.Envelope{Question: tc.question, Default: "hold the change", Kind: tc.kind}
			if tc.soon {
				deadline := now.Add(time.Hour)
				e.Deadline = &deadline
			}
			a := policy.Analyze(e, p, now)
			wantClasses, wantMissing := split(tc.class), split(tc.missing)
			if !slices.Equal(a.Classes, wantClasses) || !slices.Equal(a.Missing, wantMissing) {
				t.Errorf("analysis classes %q, missing %q; want classes %q, missing %q", a.Classes, a.Missing, wantClasses, wantMissing)
			}
			got := policy.Normalize(e, tc.raw, a, auto, tc.skip)
			if got.Outcome != tc.outcome || got.Urgency != tc.urgency {
				t.Errorf("normalized %s/%s; want %s/%s", got.Outcome, got.Urgency, tc.outcome, tc.urgency)
			}
			if tc.name == "judge adds class" {
				wantClasses = []string{"user_visible"}
			}
			if tc.name == "workflow access and missing dedupe" {
				wantMissing = append(wantMissing, "Extra item")
			}
			if !slices.Equal(got.Classes, wantClasses) {
				t.Errorf("normalized classes %q; want %q", got.Classes, wantClasses)
			}
			if tc.outcome == bounce && !slices.Equal(got.Missing, wantMissing) {
				t.Errorf("bounce missing %q; want %q", got.Missing, wantMissing)
			}
		})
	}
}

func split(value string) []string {
	if value == "" {
		return nil
	}
	return strings.Split(value, "|")
}

func TestHomelabInheritance(t *testing.T) {
	var project config.ProjectConfig
	_, err := toml.Decode(`
extends = "builtin:homelab"
blocking_window_min = 30

[spend]
one_time = 250

[class.sudo_system]
enabled = false

[class.network_firewall]
detect = [{ type = "regex", any = ["route advertisement"], exempt = ["simulation"] }]

[class.offsite]
detect = [
  { type = "field_matches", field = "location", text_regex = "remote vault" },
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
	deadline := now.Add(31 * time.Minute)
	e := types.Envelope{
		Question: "sudo update the route advertisement; $250 one-time",
		Deadline: &deadline, Default: "wait", ClassesClaimed: []string{"offsite", "sudo_system", "unknown"},
		Evidence: map[string]any{"location": "remote vault", "confirmation": []string{""}},
	}
	a := policy.Analyze(e, p, now)
	if !slices.Equal(a.Classes, []string{"network_firewall", "offsite"}) || a.DeadlineSoon || !a.DefaultHolds ||
		!slices.Equal(a.Missing, []string{"a verified restore"}) {
		t.Fatalf("unexpected analysis: %+v", a)
	}
	e.Question = "firewall simulation; $251 one-time and $50/mo; remote vault"
	e.ClassesClaimed = nil
	e.Evidence["location"] = "local"
	a = policy.Analyze(e, p, now)
	if !slices.Equal(a.Classes, []string{"purchase"}) {
		t.Fatalf("expected only purchase, got %+v", a)
	}
	e.Evidence["replica"] = "second copy"
	e.Evidence["confirmation"] = true
	a = policy.Analyze(e, p, now)
	if !slices.Equal(a.Classes, []string{"purchase", "offsite"}) || len(a.Missing) != 0 {
		t.Fatalf("unexpected structured evidence result: %+v", a)
	}
	delete(e.Evidence, "location")
	delete(e.Evidence, "replica")
	delete(e.Evidence, "confirmation")
	e.Question = "copy data to remote vault after a verified restore"
	a = policy.Analyze(e, p, now)
	if !slices.Equal(a.Classes, []string{"offsite"}) || len(a.Missing) != 0 {
		t.Fatalf("unexpected text fallback result: %+v", a)
	}

	thresholds := p.Thresholds()
	if len(thresholds) != 1 || *thresholds[0].OneTime != 250 {
		t.Fatalf("unexpected thresholds: %+v", thresholds)
	}
	*thresholds[0].OneTime = 0
	if *p.Thresholds()[0].OneTime != 250 {
		t.Fatal("threshold view mutated the policy")
	}
}

func TestStructuredPrerequisitesAndDeclaredJudgeClasses(t *testing.T) {
	p := load(t, config.ProjectConfig{Extends: "builtin:swe-ops"})
	e := types.Envelope{
		Question:       "Grant IAM and change the onboarding screen as described in the issue",
		Recommendation: "Grant the staging role and publish the attached screen.",
		ClassesClaimed: []string{"spend"},
		Subject:        &types.Subject{Key: "ISSUE-42", URL: "https://example.com/issues/42"},
		Evidence: map[string]any{
			"cost": 42, "blast_radius": "staging", "command": "apply-role", "deny_test": "restricted write",
			"renders": []any{"https://example.com/preview.png"},
		},
	}
	a := policy.Analyze(e, p, now)
	if !slices.Equal(a.Classes, []string{"spend", "access", "user_visible"}) || len(a.Missing) != 0 {
		t.Fatalf("unexpected analysis: %+v", a)
	}
	j := policy.Normalize(e, &types.JudgeOutput{Outcome: types.OutcomeAutoAnswer, Classes: []string{"unknown", "deletion"}}, a, types.OutcomeAutoAnswer, false)
	if want := []string{"access", "deletion", "spend", "user_visible"}; !reflect.DeepEqual(j.Classes, want) || j.Outcome != types.OutcomeEscalate {
		t.Fatalf("unexpected judgment: %+v", j)
	}
}

func TestRestoreSpendPrerequisites(t *testing.T) {
	p := load(t, config.ProjectConfig{Extends: "builtin:swe-ops"})
	const (
		restore = "I recommend restoring the 5291 GiB Firestore database:\n" +
			"```sh\ngcloud firestore databases restore --destination-database=restore-copy\n```\nRollback is isolated to the copy."
		cost     = "the cost: USD per day for recurring spend, or the one-time amount"
		auto     = types.OutcomeAutoAnswer
		bounce   = types.OutcomeBounce
		escalate = types.OutcomeEscalate
	)
	wantCost := []string{cost}
	judgeAddsSpend := &types.JudgeOutput{
		Outcome: escalate, Classes: []string{"spend"}, Reasoning: "Estimated $950 one-time and $26/day.",
	}
	for _, tc := range []struct {
		name, kind, price string
		p0                bool
		claimed           []string
		raw               *types.JudgeOutput
		outcome           types.Outcome
		missing           []string
	}{
		{"unpriced decision", "", "", false, nil, judgeAddsSpend, bounce, wantCost},
		{"unpriced human gate", "human_gate", "", false, nil, judgeAddsSpend, bounce, wantCost},
		{"unpriced custom kind", "custom_gate", "", false, nil, judgeAddsSpend, bounce, wantCost},
		{"unpriced claimed human gate", "human_gate", "", false, []string{"spend"}, nil, bounce, wantCost},
		{"priced restore", "", "$950 one-time, $26/day", false, nil, judgeAddsSpend, escalate, nil},
		{"priced human gate", "human_gate", "$950 one-time, $26/day", false, nil, judgeAddsSpend, escalate, nil},
		{"under both thresholds", "", "$400 one-time, $40/day", false, nil, &types.JudgeOutput{Outcome: auto}, auto, nil},
		{"over daily threshold", "", "$60/day", false, nil, nil, escalate, nil},
		{"over one-time threshold", "", "$600 one-time", false, nil, nil, escalate, nil},
		{"unpriced P0 human gate", "human_gate", "", true, nil, judgeAddsSpend, escalate, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := types.Envelope{Question: restore, Kind: tc.kind, P0: tc.p0, ClassesClaimed: tc.claimed}
			if tc.raw == judgeAddsSpend && tc.price != "" {
				// The judge can classify structured cost evidence independently of the text detector.
				e.Evidence = map[string]any{"cost": tc.price}
			} else if tc.price != "" {
				e.Question += " " + tc.price
			}
			a := policy.Analyze(e, p, now)
			if tc.raw == judgeAddsSpend && (len(a.Classes) != 0 || len(a.Missing) != 0) {
				t.Fatalf("restore should require judge classification, got %+v", a)
			}
			j := policy.Normalize(e, tc.raw, a, auto, false)
			var wantClasses []string
			if tc.outcome != auto {
				wantClasses = []string{"spend"}
			}
			if j.Outcome != tc.outcome || !slices.Equal(j.Classes, wantClasses) || !slices.Equal(j.Missing, tc.missing) {
				t.Fatalf("got %+v, want %s with classes %q and missing %q", j, tc.outcome, wantClasses, tc.missing)
			}
			if tc.p0 && j.Urgency != types.UrgencyBlocking {
				t.Fatalf("P0 must remain blocking, got %+v", j)
			}
		})
	}
}

func TestEvidencedClassRemoval(t *testing.T) {
	p := load(t, config.ProjectConfig{Extends: "builtin:swe-ops"})
	auto := types.OutcomeAutoAnswer
	bounce := types.OutcomeBounce
	escalate := types.OutcomeEscalate
	remove := func(class, evidence string) types.ClassRemoval {
		return types.ClassRemoval{Class: class, Evidence: evidence}
	}
	// Keyword-detected `access` with missing prerequisites: read-only work on an
	// already-approved service account whose request names no grant at all.
	readonly := "Report the binding state using the existing approved service account; " +
		"keep deployments in place and hold closeout"
	rec := "a concrete recommendation the approver can accept in one tap"

	t.Run("evidenced removal clears the class and its prerequisites", func(t *testing.T) {
		e := types.Envelope{Question: readonly, Default: "hold closeout"}
		a := policy.Analyze(e, p, now)
		if !slices.Equal(a.Classes, []string{"access"}) || len(a.Missing) == 0 {
			t.Fatalf("expected keyword access floor, got %+v", a)
		}
		j := policy.Normalize(e, &types.JudgeOutput{
			Outcome: auto, Decision: "Run the read-only report.",
			ClassesRemoved: []types.ClassRemoval{
				remove("access", "read-only check on an already-approved service account; no grant or credential change"),
			},
		}, a, auto, false)
		if j.Outcome != auto || len(j.Classes) != 0 || !slices.Equal(j.ClassesRemoved, []string{"access"}) {
			t.Fatalf("expected cleared auto_answer, got %+v", j)
		}
	})

	t.Run("unevidenced removal is ignored and the floor bounces", func(t *testing.T) {
		e := types.Envelope{Question: readonly, Default: "hold closeout"}
		a := policy.Analyze(e, p, now)
		j := policy.Normalize(e, &types.JudgeOutput{
			Outcome: auto, ClassesRemoved: []types.ClassRemoval{remove("access", "")},
		}, a, auto, false)
		if j.Outcome != bounce || !slices.Equal(j.Classes, []string{"access"}) || len(j.ClassesRemoved) != 0 {
			t.Fatalf("expected floor bounce, got %+v", j)
		}
	})

	t.Run("removing an undetected class is ignored", func(t *testing.T) {
		e := types.Envelope{Question: readonly, Default: "hold closeout"}
		a := policy.Analyze(e, p, now)
		j := policy.Normalize(e, &types.JudgeOutput{
			Outcome: auto, ClassesRemoved: []types.ClassRemoval{
				remove("spend", "no money involved"), remove("missing", "not a class"),
			},
		}, a, auto, false)
		if j.Outcome != bounce || !slices.Equal(j.Classes, []string{"access"}) {
			t.Fatalf("expected access bounce, got %+v", j)
		}
	})

	t.Run("claimed class is never removable", func(t *testing.T) {
		e := types.Envelope{Question: readonly, Default: "hold closeout", ClassesClaimed: []string{"access"}}
		a := policy.Analyze(e, p, now)
		j := policy.Normalize(e, &types.JudgeOutput{
			Outcome: auto, ClassesRemoved: []types.ClassRemoval{
				remove("access", "the request says read-only"),
			},
		}, a, auto, false)
		if j.Outcome != bounce || !slices.Equal(j.Classes, []string{"access"}) || len(j.ClassesRemoved) != 0 {
			t.Fatalf("expected claimed class to hold, got %+v", j)
		}
	})

	t.Run("structural detections are never removable", func(t *testing.T) {
		e := types.Envelope{Question: "approve PR head", Kind: "ui_approval"}
		a := policy.Analyze(e, p, now)
		j := policy.Normalize(e, &types.JudgeOutput{
			Outcome: auto, ClassesRemoved: []types.ClassRemoval{
				remove("user_visible", "internal tooling only"),
			},
		}, a, auto, false)
		if j.Outcome != escalate || !slices.Equal(j.Classes, []string{"user_visible"}) || len(j.ClassesRemoved) != 0 {
			t.Fatalf("expected kind_is class to hold, got %+v", j)
		}
		e = types.Envelope{Question: "add a node pool at $60/day", Default: "hold"}
		a = policy.Analyze(e, p, now)
		j = policy.Normalize(e, &types.JudgeOutput{
			Outcome: auto, ClassesRemoved: []types.ClassRemoval{
				remove("spend", "the team already pays for it"),
			},
		}, a, auto, false)
		if j.Outcome != bounce || !slices.Equal(j.Classes, []string{"spend"}) || len(j.ClassesRemoved) != 0 {
			t.Fatalf("expected money_threshold class to hold, got %+v", j)
		}
	})

	t.Run("removal releases only the removed class's prerequisites", func(t *testing.T) {
		e := types.Envelope{
			Question: "I recommend deleting the scratch records table described in the issue with the deploy service account",
			Default:  "hold",
		}
		a := policy.Analyze(e, p, now)
		if !slices.Equal(a.Classes, []string{"deletion", "access"}) {
			t.Fatalf("expected deletion and access, got %+v", a)
		}
		j := policy.Normalize(e, &types.JudgeOutput{
			Outcome: auto, ClassesRemoved: []types.ClassRemoval{
				remove("access", "the deploy service account is already authorized; nothing grants or revokes access"),
			},
		}, a, auto, false)
		// deletion survives and keeps its own direct_refs gap; the access-only
		// command and deny_test gaps are released with the removed class.
		if j.Outcome != bounce || !slices.Equal(j.Classes, []string{"deletion"}) ||
			!slices.Equal(j.Missing, []string{"inline concrete facts and direct clickable links (do not point vaguely at linked material)"}) {
			t.Fatalf("expected deletion bounce with only its own gap, got %+v", j)
		}
	})

	t.Run("a surviving class keeps shared prerequisites", func(t *testing.T) {
		e := types.Envelope{
			Question: "delete the scratch records table described in the issue with the deploy service account",
			Default:  "hold",
		}
		a := policy.Analyze(e, p, now)
		j := policy.Normalize(e, &types.JudgeOutput{
			Outcome: auto, ClassesRemoved: []types.ClassRemoval{
				remove("access", "existing authorized account; no grant"),
			},
		}, a, auto, false)
		want := []string{rec, "inline concrete facts and direct clickable links (do not point vaguely at linked material)"}
		if j.Outcome != bounce || !slices.Equal(j.Missing, want) {
			t.Fatalf("expected shared prerequisite to survive, got %+v", j)
		}
	})

	t.Run("an added class keeps its own prerequisites after a removal", func(t *testing.T) {
		e := types.Envelope{Question: readonly, Default: "hold closeout"}
		a := policy.Analyze(e, p, now)
		j := policy.Normalize(e, &types.JudgeOutput{
			Outcome: auto,
			Classes: []string{"spend"},
			ClassesRemoved: []types.ClassRemoval{
				remove("access", "existing authorized account; no grant"),
			},
		}, a, auto, false)
		want := []string{rec, "the cost: USD per day for recurring spend, or the one-time amount", "the blast radius and how to roll it back"}
		if j.Outcome != bounce || !slices.Equal(j.Classes, []string{"spend"}) ||
			!slices.Equal(j.ClassesRemoved, []string{"access"}) || !slices.Equal(j.Missing, want) {
			t.Fatalf("expected only the added class's prerequisites, got %+v", j)
		}
	})
}

func TestP0MissingInformationNeedsHumanReview(t *testing.T) {
	p := load(t, config.ProjectConfig{Extends: "builtin:swe-ops"})
	e := types.Envelope{Question: "restore queue processing", P0: true}
	a := policy.Analyze(e, p, now)
	j := policy.Normalize(e, &types.JudgeOutput{
		Outcome: types.OutcomeBounce, Missing: []string{"the failing queue"},
	}, a, types.OutcomeAutoAnswer, false)
	if j.Outcome != types.OutcomeEscalate || j.Urgency != types.UrgencyBlocking || len(j.Classes) != 0 {
		t.Fatalf("unexpected P0 decision: %+v", j)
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
		{Classes: map[string]config.ClassConfig{"test": {Requires: []string{"undefined"}}}},
		{Classes: map[string]config.ClassConfig{"test": {Detect: []config.Detector{{Type: "regex", Any: []string{"["}}}}}},
		{Classes: map[string]config.ClassConfig{"test": {Detect: []config.Detector{{Type: "unknown"}}}}},
	} {
		if _, err := policy.Load(project); err == nil {
			t.Errorf("invalid policy accepted: %+v", project)
		}
	}
}
