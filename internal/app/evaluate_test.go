package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/cli"
	"github.com/Git-on-my-level/agent-condom/internal/config"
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
