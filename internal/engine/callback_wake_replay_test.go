package engine_test

import (
	"errors"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func TestCallbackWakeReplayAfterManualRetry(t *testing.T) {
	ctx := t.Context()
	f := setup(t, t.TempDir(), cfg(), judgment(types.OutcomeAutoAnswer))
	env := packet("wake-replay")
	env.Callback = &types.CallbackSpec{Type: types.CallbackExec, Argv: []string{"/bin/true"}}
	first := intake(t, f, env)
	if _, err := f.db.CloseEscalation(ctx, first.ID, types.ClosedInfo{State: types.ClosedAutoAnswered, Text: "yes"}); err != nil {
		t.Fatal(err)
	}
	duplicate, err := f.engine.Intake(ctx, env)
	if err != nil || duplicate.Created || duplicate.Escalation.ID != first.ID {
		t.Fatalf("duplicate intake: %+v, %v", duplicate, err)
	}
	due, err := f.db.DueCallbacks(ctx)
	if err != nil || len(due) != 1 {
		t.Fatalf("due after duplicate: %+v, %v", due, err)
	}
	stale := due[0]
	// Two workers observed the same due callback before an operator rescheduled it.
	f.clock.Advance(time.Second)
	if err := f.db.RetryCallback(ctx, stale.CallbackID); err != nil {
		t.Fatal(err)
	}
	if err := f.db.CompleteCallback(ctx, stale); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("old completion: %v", err)
	}
	if err := f.db.FailCallback(ctx, stale, false, "late failure", 6); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("old failure: %v", err)
	}
	fresh, err := f.db.DueCallbacks(ctx)
	if err != nil || len(fresh) != 1 || fresh[0].CallbackID != stale.CallbackID || fresh[0].Attempts != 0 {
		t.Fatalf("retry lost: %+v, %v", fresh, err)
	}
	if err := f.db.CompleteCallback(ctx, fresh[0]); err != nil {
		t.Fatal(err)
	}
	if err := f.db.FailCallback(ctx, fresh[0], true, "late retry", 6); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("second worker reopened delivered callback: %v", err)
	}
	all, err := f.db.ListCallbacks(ctx)
	if err != nil || len(all) != 1 || all[0].Status != types.CallbackDone || all[0].Attempts != 1 || all[0].NextRetryAt != nil {
		t.Fatalf("durable delivery: %+v, %v", all, err)
	}
}
