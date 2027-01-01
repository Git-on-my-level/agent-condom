package engine_test

import (
	"slices"
	"testing"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func TestDriverBounceClosesEscalationAsBounced(t *testing.T) {
	f := setup(t, t.TempDir(), cfg(), judgment(types.OutcomeEscalate))
	f.router.deliverErr["operator"] = &types.BounceError{
		Missing: []string{"include at least 2 concrete clickable options"},
	}
	item := intake(t, f, packet("bounce-desk-options"))
	tick(t, f)

	assertClosed(t, f, item.ID, types.ClosedBounced)
	got := escalation(t, f, item.ID)
	if got.Judged == nil || got.Judged.Outcome != types.OutcomeBounce || got.Judged.Guard != "desk_structured_options" {
		t.Fatalf("unexpected judged after driver bounce: %+v", got.Judged)
	}
	if !slices.Contains(got.Judged.Missing, "include at least 2 concrete clickable options") {
		t.Fatalf("missing items not persisted on bounce: %+v", got.Judged.Missing)
	}
}

func TestDriverBounceLoopRoutesAlertChainWithoutDeliveryIDCollision(t *testing.T) {
	options := cfg()
	options.Alerts.Chain = []string{"alert_chan"}
	f := setup(t, t.TempDir(), options, judgment(types.OutcomeEscalate))
	f.router.deliverErr["operator"] = &types.BounceError{
		Missing: []string{"include at least 2 concrete clickable options"},
	}

	env := packet("loop")
	env.Subject = &types.Subject{Key: "SCA-123"}
	env.Asker = &types.Asker{ID: "agent-1", Kind: "agent"}
	for _, key := range []string{"loop-1", "loop-2"} {
		env.IdempotencyKey = key
		item := intake(t, f, env)
		tick(t, f)
		assertClosed(t, f, item.ID, types.ClosedBounced)
	}
	// Third bounce for the same subject hits the bounce-loop alert chain.
	env.IdempotencyKey = "loop-3"
	third := intake(t, f, env)
	tick(t, f)
	got := escalation(t, f, third.ID)
	if got.Closed != nil {
		t.Fatalf("third bounce should route to alert chain, not close bounced: %+v", got.Closed)
	}
	deliveredAlert := false
	for _, d := range f.router.delivered {
		if d.channel == "alert_chan" && d.request.EscalationID == third.ID && d.request.AlertCondition == "bounce_loop" {
			deliveredAlert = true
		}
	}
	if !deliveredAlert {
		t.Fatalf("expected bounce_loop delivery on alert_chan, got %+v", f.router.delivered)
	}
}
