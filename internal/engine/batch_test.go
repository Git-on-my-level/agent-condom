package engine_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/engine"
	"github.com/Git-on-my-level/agent-condom/internal/policy"
	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func TestSubscribedDecisions(t *testing.T) {
	c := cfg()
	p := c.Projects["default"]
	p.SubscribeDuplicates = true
	c.Projects["default"] = p
	root := ""
	f := setup(t, t.TempDir(), c, func(_ context.Context, req engine.EvaluationRequest) (types.Judged, error) {
		return types.Judged{Outcome: types.OutcomeEscalate, DuplicateOf: root}, nil
	})
	var ids []string
	for i := range 4 {
		env := packet(fmt.Sprintf("request-%d", i))
		env.Callback = &types.CallbackSpec{Type: types.CallbackExec, Argv: []string{"/bin/sh", "-c", "exit 0"}}
		item := intake(t, f, env)
		ids = append(ids, item.ID)
		tick(t, f)
		root = ids[0]
	}
	if len(f.router.delivered) != 1 {
		t.Fatalf("deliveries %d", len(f.router.delivered))
	}
	status, err := f.db.Status(t.Context())
	if err != nil || status.Stock[types.StateReceived] != 0 || status.Stock[types.StateDelivered] != 1 {
		t.Fatalf("stock %+v %v", status, err)
	}
	if _, err := f.engine.Resolve(t.Context(), root, store.Resolution{Token: f.router.delivered[0].request.AnswerToken, Text: "confirmed", By: "operator"}); err != nil {
		t.Fatal(err)
	}
	tick(t, f)
	for _, id := range ids[1:] {
		assertClosed(t, f, id, types.ClosedDuplicate)
	}
	callbacks, err := f.db.ListCallbacks(t.Context())
	if err != nil || len(callbacks) != 4 {
		t.Fatalf("callbacks %d, %v", len(callbacks), err)
	}
	root = "unknown"
	intake(t, f, packet("miss"))
	tick(t, f)
	if len(f.router.delivered) != 2 {
		t.Fatal("invalid match suppressed a decision")
	}
}

func TestBatchChores(t *testing.T) {
	c := cfg()
	p := c.Projects["default"]
	p.BatchChores = true
	c.Projects["default"] = p
	f := setup(t, t.TempDir(), c, judgment(types.OutcomeChore))
	for i := range 10 {
		env := packet(fmt.Sprint(i))
		env.Callback = &types.CallbackSpec{Type: types.CallbackExec, Argv: []string{"/bin/sh", "-c", "exit 0"}}
		id := intake(t, f, env).ID
		tick(t, f)
		assertClosed(t, f, id, types.ClosedChore)
	}
	if len(f.router.delivered) != 0 {
		t.Fatal("chore delivered")
	}
	urgent := packet("urgent")
	urgent.P0 = true
	intake(t, f, urgent)
	tick(t, f)
	if len(f.router.delivered) != 1 {
		t.Fatal("P0 held")
	}
}

// A contradictory auto-answer follows the chore path through the live engine.
func TestCannotExecuteAnswerNeverCloses(t *testing.T) {
	const guard = "auto_answer on an action no agent can execute"
	pack, err := policy.Load(config.ProjectConfig{Extends: "builtin:swe-ops"})
	if err != nil {
		t.Fatal(err)
	}
	exec := &types.CallbackSpec{Type: types.CallbackExec, Argv: []string{"/bin/sh", "-c", "exit 0"}}
	for _, tc := range []struct {
		name, question, guard string
		batch                 bool
		callback              *types.CallbackSpec
		want                  types.Outcome
		urgency               types.Urgency
	}{
		{"batched", "Run the diagnostic?", guard, true, exec, types.OutcomeChore, types.UrgencyAsync},
		{"batching off", "Run the diagnostic?", guard + "; batching unavailable", false, exec, types.OutcomeEscalate, types.UrgencyAsync},
		{"wait callback", "Run the diagnostic?", guard + "; batching unavailable", true, &types.CallbackSpec{Type: types.CallbackWait}, types.OutcomeEscalate, types.UrgencyAsync},
		// The P0 text signal must stay blocking, as replay reports it.
		{"P0 signal", "SEV1: run the diagnostic?", guard, true, exec, types.OutcomeEscalate, types.UrgencyBlocking},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := cfg()
			p := c.Projects["default"]
			p.BatchChores = tc.batch
			c.Projects["default"] = p
			f := setup(t, t.TempDir(), c, func(_ context.Context, req engine.EvaluationRequest) (types.Judged, error) {
				env := req.Escalation.Envelope
				raw := types.JudgeOutput{Outcome: types.OutcomeAutoAnswer, Decision: "Run it yourself.", Recommendation: "Run `tool doctor`.", CannotExecute: true}
				j := policy.Normalize(env, &raw, policy.Analyze(env, pack, testTime), types.OutcomeEscalate, false)
				j.JudgeRaw = []byte(`{"outcome":"auto_answer","cannot_execute":true}`)
				return j, nil
			})
			env := packet("step")
			env.Question, env.Callback = tc.question, tc.callback
			id := intake(t, f, env).ID
			tick(t, f)
			got := escalation(t, f, id)
			j := got.Judged
			if j.Outcome != tc.want || j.Urgency != tc.urgency || j.Override() != tc.guard || j.Decision != "" || !j.CannotExecute {
				t.Fatalf("judged = %+v", j)
			}
			if tc.want == types.OutcomeChore {
				if closed := assertClosed(t, f, id, types.ClosedChore); closed.Text != "" || len(f.router.delivered) != 0 {
					t.Fatalf("closed = %+v, deliveries %d", closed, len(f.router.delivered))
				}
			} else if got.Closed != nil || len(f.router.delivered) != 1 {
				t.Fatalf("closed = %+v, deliveries %d", got.Closed, len(f.router.delivered))
			}
		})
	}
}
