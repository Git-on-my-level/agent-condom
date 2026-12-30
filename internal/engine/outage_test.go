package engine_test

import (
	"context"
	"fmt"
	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/engine"
	"github.com/Git-on-my-level/agent-condom/internal/judge"
	"github.com/Git-on-my-level/agent-condom/internal/policy"
	"github.com/Git-on-my-level/agent-condom/internal/types"
	"testing"
	"time"
)

func TestJudgeOutage(t *testing.T) {
	options := cfg()
	options.Judge.Final = types.OutcomeHold
	options.Judge.Chain = []config.JudgeRunner{{Argv: []string{"sh", "-c", "exit 1"}, Attempts: 1}}
	runner := judge.NewChainRunner(options.Judge, config.ProjectConfig{})
	f := setup(t, t.TempDir(), options, func(ctx context.Context, req engine.EvaluationRequest) (types.Judged, error) {
		j, _ := runner.Run(ctx, req.Escalation.Envelope, policy.Policy{}, testTime, nil, false)
		return j, nil
	})
	var ids []string
	for i := range 20 {
		ids = append(ids, intake(t, f, packet(fmt.Sprint(i))).ID)
	}
	tick(t, f)
	for _, id := range ids {
		item := escalation(t, f, id)
		if item.Judged == nil || item.Judged.Outcome != types.OutcomeHold || item.Judged.JudgeError == "" || item.Closed != nil {
			t.Fatalf("lost hold: %+v", item)
		}
	}
	if len(f.router.delivered) != 0 || len(f.router.alerts) != 1 {
		t.Fatal("expected one alert and zero deliveries")
	}
	p := packet("urgent")
	p.P0 = true
	intake(t, f, p)
	tick(t, f)
	if len(f.router.delivered) != 1 {
		t.Fatal("P0 did not route")
	}
	f.clock.Advance(8 * 24 * time.Hour)
	tick(t, f)
	if len(f.router.alerts) != 1 {
		t.Fatal("repeat alert")
	}
	runner.Config.Chain[0].Argv = []string{"sh", "-c", `echo '{"outcome":"auto_answer","decision":"recovered"}'`}
	f.clock.Advance(time.Minute)
	tick(t, f)
	for _, id := range ids {
		assertClosed(t, f, id, types.ClosedAutoAnswered)
	}
}
