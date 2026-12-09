package engine_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/engine"
	"github.com/Git-on-my-level/agent-condom/internal/router"
	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

// recordingDriver delivers to a per-delivery handle and records withdrawals.
type recordingDriver struct{ withdrawn []string }

func (d *recordingDriver) Deliver(_ context.Context, req types.DeliverRequest) (types.DeliverResponse, error) {
	return types.DeliverResponse{Status: types.DeliveryDelivered, Handle: "h-" + req.DeliveryID}, nil
}
func (d *recordingDriver) Find(context.Context, types.FindRequest) (types.FindResponse, error) {
	return types.FindResponse{}, nil
}
func (d *recordingDriver) Withdraw(_ context.Context, req types.WithdrawRequest) error {
	d.withdrawn = append(d.withdrawn, req.Handle)
	return nil
}
func (d *recordingDriver) OpenCount(context.Context, types.OpenCountRequest) (types.OpenCountResponse, error) {
	return types.OpenCountResponse{}, nil
}
func (d *recordingDriver) Poll(context.Context, types.PollRequest) (types.PollResponse, error) {
	return types.PollResponse{}, nil
}

// localRouter adapts the production local router to the engine contract.
type localRouter struct{ *router.Router }

func (r localRouter) Deliver(ctx context.Context, ch string, req engine.RouteRequest) (types.DeliverResponse, error) {
	return r.Router.Deliver(ctx, ch, req.DeliverRequest, "")
}
func (r localRouter) Alert(context.Context, string, engine.AlertNotification) error { return nil }

// The stale handoff must reach the driver: the delivery being withdrawn is
// still live on an open escalation, and must not block its own withdrawal.
func TestStaleWithdrawalReachesTheDriverThroughTheLocalRouter(t *testing.T) {
	options := agingConfig()
	options.Channels["t3"] = config.ChannelConfig{Home: "*", StaleAfter: "24h", StaleChain: []string{"inbox"}}
	options.Channels["inbox"] = config.ChannelConfig{Home: "*"}
	clock := types.NewFakeClock(testTime)
	dir := t.TempDir()
	db, err := store.Open(t.Context(), store.Options{DataDir: dir, CorpusDir: filepath.Join(dir, "corpus"), Node: "node", Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	t3, inbox := &recordingDriver{}, &recordingDriver{}
	local := router.NewLocal("node", options, map[string]types.Driver{"t3": t3, "inbox": inbox}, db, clock)
	eng, err := engine.New(db, judgment(types.OutcomeEscalate), localRouter{local}, engine.Options{Config: options, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	result, err := eng.Intake(t.Context(), packet("stale-real-router"))
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	clock.Advance(25 * time.Hour)
	if err := eng.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := "h-" + result.Escalation.ID + ":delivery:0"
	if len(t3.withdrawn) != 1 || t3.withdrawn[0] != want {
		t.Fatalf("driver withdrawals = %v, want [%s]", t3.withdrawn, want)
	}
	if len(inbox.withdrawn) != 0 {
		t.Fatalf("batch copy was withdrawn: %v", inbox.withdrawn)
	}
}
