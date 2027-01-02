package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/cli"
	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/replay"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

// SPEC: replay measures the judge alone; only live judgment and eval verify.
func TestRejudgeSkipsVerifyAutoAnswer(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "verified")
	cfg := &config.Config{
		Projects: map[string]config.ProjectConfig{"default": {Mode: config.ModeLive}},
		Judge: config.JudgeConfig{
			Final: types.OutcomeEscalate,
			Chain: []config.JudgeRunner{{Argv: []string{"/bin/sh", "-c", `cat >/dev/null; printf '%s' '{"outcome":"auto_answer","decision":"Do it."}'`}}},
			VerifyAutoAnswer: &config.VerifyConfig{
				Argv: []string{"/bin/sh", "-c", `cat >/dev/null; touch "$MARKER"; printf '%s' '{"escalate":true,"reason":"verified"}'`},
				Env:  map[string]string{"MARKER": marker}, Timeout: "5s",
			},
		},
	}
	e, err := newEvaluator(cfg, types.NewFakeClock(testNow))
	if err != nil {
		t.Fatal(err)
	}
	entry := types.CorpusEntry{Envelope: types.Envelope{Project: "default", Question: "Proceed?"}}
	judged, _, err := replayEvaluator{e}.Evaluate(t.Context(), entry, true)
	if err != nil || judged.Outcome != types.OutcomeAutoAnswer {
		t.Fatalf("rejudge = %+v, %v", judged, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("replay --rejudge ran verify_auto_answer: %v", err)
	}
	judged, err = e.run(t.Context(), entry.Envelope, testNow, nil, cli.EvalOptions{})
	if err != nil || judged.Outcome != types.OutcomeEscalate {
		t.Fatalf("eval did not verify: %+v, %v", judged, err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("eval skipped verify_auto_answer: %v", err)
	}
}

var testNow = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func TestConcurrentReplayEvaluator(t *testing.T) {
	cfg := &config.Config{
		Projects: map[string]config.ProjectConfig{"default": {
			Extends:    "builtin:swe-ops",
			Precedents: []config.StaticPrecedent{{ID: "rule", RuleText: "Check the release."}},
			Routes:     []config.Route{{Chain: []string{"desk"}}},
		}},
		Judge: config.JudgeConfig{Chain: []config.JudgeRunner{{
			Argv: []string{"/bin/sh", "-c", `test -s "$1" && grep -q "Check the release" && printf '%s' "$RESULT"`, "judge", "{request_file}"},
			Env:  map[string]string{"RESULT": `{"outcome":"escalate","reasoning":"live","precedent_ids":["rule"]}`},
		}}},
	}
	e, err := (Runtime{}).ReplayEvaluator(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	entry := types.CorpusEntry{
		Envelope: types.Envelope{Project: "default", Question: "Proceed with the release?"},
		JudgeRaw: []byte(`{"outcome":"escalate","reasoning":"recorded","precedent_ids":["rule"]}`),
	}
	for i := range 16 {
		t.Run("shared", func(t *testing.T) {
			t.Parallel()
			rejudge := i%2 == 0
			want := "recorded"
			if rejudge {
				want = "live"
			}
			j, route, err := e.Evaluate(t.Context(), entry, rejudge)
			if err != nil || j.JudgeError != "" || route != "desk" || j.Reasoning != want ||
				len(j.PrecedentsCited) != 1 || j.PrecedentsCited[0] != "rule" {
				t.Fatalf("rejudge=%v: %+v route=%s err=%v", rejudge, j, route, err)
			}
		})
	}
}

func TestReplayHandsOnCorpus(t *testing.T) {
	const (
		auto     = types.OutcomeAutoAnswer
		bounce   = types.OutcomeBounce
		chore    = types.OutcomeChore
		escalate = types.OutcomeEscalate

		guard      = "auto_answer on an action no agent can execute"
		classGuard = guard + " (class human_only)"
		promoted   = guard + "; batching unavailable"
		human      = `{"outcome":"auto_answer","decision":"Run it yourself.","recommendation":"Run ` + "`tool doctor`" + `.","cannot_execute":true}`
	)
	type result struct {
		outcome types.Outcome
		guard   string
		route   string
		urgency types.Urgency
	}
	same := func(r result) [2]result { return [2]result{r, r} }
	exec := &types.CallbackSpec{Type: types.CallbackExec, Argv: []string{"/bin/true"}}
	step := types.Envelope{Question: "Run the read-only diagnostic on the offline laptop? No agent can reach it.", Callback: exec}
	with := func(edit func(*types.Envelope)) types.Envelope {
		env := step
		edit(&env)
		return env
	}
	// want holds the results with batch_chores on, then off.
	rows := []struct {
		key      string
		env      types.Envelope
		raw      string
		baseline types.Outcome
		want     [2]result
	}{
		{"routine", types.Envelope{Question: "Rerun the unit tests?"}, `{"outcome":"auto_answer","decision":"Rerun them."}`, auto,
			same(result{auto, "", "", types.UrgencyAsync})},
		{"reserved", types.Envelope{Question: "Delete the archive?"}, `{"outcome":"escalate","classes":["deletion"]}`, escalate,
			same(result{escalate, "", "async", types.UrgencyAsync})},
		{"step", step, human, auto,
			[2]result{{chore, guard, "", types.UrgencyAsync}, {escalate, promoted, "async", types.UrgencyAsync}}},
		{"step-class", step, `{"outcome":"auto_answer","classes":["human_only"],"decision":"Run it."}`, auto,
			[2]result{{chore, classGuard, "", types.UrgencyAsync}, {escalate, promoted + " (class human_only)", "async", types.UrgencyAsync}}},
		{"step-wait", with(func(e *types.Envelope) { e.Callback = &types.CallbackSpec{Type: types.CallbackWait} }), human, auto,
			same(result{escalate, promoted, "async", types.UrgencyAsync})},
		{"step-no-callback", with(func(e *types.Envelope) { e.Callback = nil }), human, auto,
			same(result{escalate, promoted, "async", types.UrgencyAsync})},
		{"step-p0", with(func(e *types.Envelope) { e.P0 = true }), human, auto,
			same(result{escalate, guard, "urgent", types.UrgencyBlocking})},
		{"step-blocking", step, `{"outcome":"auto_answer","cannot_execute":true,"blocking_now":true}`, auto,
			same(result{escalate, guard, "urgent", types.UrgencyBlocking})},
		{"step-gate", with(func(e *types.Envelope) { e.Kind = "human_gate" }), human, auto,
			same(result{escalate, guard, "async", types.UrgencyAsync})},
		{"chore", step, `{"outcome":"chore","recommendation":"Run it.","cannot_execute":true}`, chore,
			[2]result{{chore, "", "", types.UrgencyAsync}, {escalate, "batching unavailable", "async", types.UrgencyAsync}}},
		{"mixed", step, `{"outcome":"escalate","classes":["access"],"cannot_execute":true}`, escalate,
			same(result{escalate, "", "async", types.UrgencyAsync})},
		{"missing", types.Envelope{Question: "Delete it?"}, `{"outcome":"bounce","classes":["deletion"],"missing":["what to delete"]}`, bounce,
			same(result{bounce, "", "", types.UrgencyAsync})},
		{"approval", with(func(e *types.Envelope) { e.ApprovalRequirement = "A fresh review is required." }), human, escalate,
			same(result{escalate, "", "urgent", types.UrgencyBlocking})},
		// An output with neither signal is the judge's call, and replay flags it.
		{"chore-leak", step, `{"outcome":"auto_answer","decision":"Run it."}`, chore,
			same(result{auto, "", "", types.UrgencyAsync})},
	}
	dir, raws := t.TempDir(), t.TempDir()
	corpus, err := os.Create(filepath.Join(dir, "2026-01-02.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		row.env.Project, row.env.IdempotencyKey = "default", row.key
		entry := types.CorpusEntry{Envelope: row.env, JudgeRaw: json.RawMessage(row.raw), Decision: row.baseline, Urgency: types.UrgencyAsync, EvaluatedAt: &testNow}
		if row.baseline == escalate {
			route := "async"
			entry.Route = &route
		}
		if err := json.NewEncoder(corpus).Encode(entry); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(raws, row.key), []byte(row.raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := corpus.Close(); err != nil {
		t.Fatal(err)
	}
	keys := func(deltas []replay.Delta) []string {
		out := []string{}
		for _, d := range deltas {
			out = append(out, d.IdempotencyKey)
		}
		return out
	}

	for i, batch := range []bool{true, false} {
		cfg := &config.Config{
			Projects: map[string]config.ProjectConfig{"default": {
				Extends: "builtin:swe-ops", BatchChores: batch,
				Routes: []config.Route{{Urgency: types.UrgencyBlocking, Chain: []string{"urgent"}}, {Chain: []string{"async"}}},
			}},
			// The stub judge repeats the recorded output for each request.
			Judge: config.JudgeConfig{Final: escalate, Chain: []config.JudgeRunner{{
				Argv: []string{"/bin/sh", "-c", `cat >/dev/null; key=$(sed -n 's/.*"idempotency_key":"\([^"]*\)".*/\1/p' "$1"); cat "$RAWS/$key"`, "judge", "{request_file}"},
				Env:  map[string]string{"RAWS": raws},
			}}},
		}
		e, err := (Runtime{}).ReplayEvaluator(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		offline, err := replay.RunWithOptions(t.Context(), dir, e, replay.Options{IncludeEntries: true})
		if err != nil || len(offline.Entries) != len(rows) {
			t.Fatalf("batch=%v: %d entries, %v", batch, len(offline.Entries), err)
		}
		var overrides, noise, urgency []string
		for n, row := range rows {
			got, want := offline.Entries[n], row.want[i]
			if c := got.Candidate; c != (replay.Snapshot{Guard: want.guard, Outcome: want.outcome, Urgency: want.urgency, Route: want.route}) {
				t.Errorf("batch=%v %s: got %+v, want %+v", batch, row.key, c, want)
			}
			if want.outcome != auto && got.Decision != "" {
				t.Errorf("batch=%v %s: answer text survived: %q", batch, row.key, got.Decision)
			}
			// Replay also infers an override when a receipt contradicts its raw output.
			if want.guard != "" || got.Baseline.Guard != "" {
				overrides = append(overrides, row.key)
			}
			if row.baseline == auto && want.outcome == escalate {
				noise = append(noise, row.key)
			}
			if want.urgency == types.UrgencyBlocking {
				urgency = append(urgency, row.key)
			}
		}
		if got := keys(offline.Leaks); !slices.Equal(got, []string{"chore-leak"}) {
			t.Errorf("batch=%v: leaks %q", batch, got)
		}
		if !slices.Equal(keys(offline.Overrides), overrides) || !slices.Equal(keys(offline.NoiseDelta), noise) ||
			!slices.Equal(keys(offline.UrgencyOrRouteDelta), urgency) || len(offline.BounceDelta) != 0 {
			t.Errorf("batch=%v: overrides %q, noise %q, urgency or route %q, bounces %q", batch,
				keys(offline.Overrides), keys(offline.NoiseDelta), keys(offline.UrgencyOrRouteDelta), keys(offline.BounceDelta))
		}
		live, err := replay.RunWithOptions(t.Context(), dir, e, replay.Options{IncludeEntries: true, Rejudge: true, Concurrency: 4})
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range []*replay.Matrix{&offline, &live} {
			for n := range m.Entries {
				m.Entries[n].LatencyMS = 0
			}
		}
		if !reflect.DeepEqual(offline, live) {
			t.Errorf("batch=%v: rejudge differs\noffline %+v\nlive %+v", batch, offline, live)
		}
	}
}
