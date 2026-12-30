package engine_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/Git-on-my-level/agent-condom/internal/engine"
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
