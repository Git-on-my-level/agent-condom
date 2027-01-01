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
