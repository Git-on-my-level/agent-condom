package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/engine"
	"github.com/Git-on-my-level/agent-condom/internal/router"
	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func TestPendingFindBackoff(t *testing.T) {
	options := cfg()
	options.Channels = map[string]config.ChannelConfig{"operator": {Driver: "t3"}}
	f := setup(t, t.TempDir(), options, judgment(types.OutcomeEscalate))
	env := packet("retry-find")
	env.Subject = &types.Subject{Key: "task-1"}
	item := intake(t, f, env)
	id := item.ID + ":delivery:0"
	if _, err := f.db.BeginDelivery(t.Context(), types.Delivery{DeliveryID: id, EscalationID: item.ID, Channel: "operator"}); err != nil {
		t.Fatal(err)
	}
	f.router.findErr = map[string]error{"operator": types.ErrTransient}
	due := f.clock.Now().Add(30 * time.Second)
	tick(t, f)
	if f.router.lastFind.Options["subject_key"] != "task-1" {
		t.Fatalf("Find missing T3 subject: %+v", f.router.lastFind)
	}
	f.clock.Advance(time.Second)
	tick(t, f)
	d, err := f.db.GetDelivery(t.Context(), id)
	if err != nil || f.router.finds != 1 || d.Status != types.DeliveryPending || d.NextRetryAt == nil || !d.NextRetryAt.Equal(due) {
		t.Fatalf("finds=%d delivery=%+v err=%v", f.router.finds, d, err)
	}
	f.clock.Advance(30 * time.Second)
	tick(t, f)
	if f.router.finds != 2 || len(f.router.delivered) != 0 {
		t.Fatalf("finds=%d sends=%d", f.router.finds, len(f.router.delivered))
	}
}

func TestRecoveredEmptyFindRequeuesForSend(t *testing.T) {
	options := cfg()
	options.Alerts.UndeliverableRequeue = []string{"5m"}
	f := setup(t, t.TempDir(), options, judgment(types.OutcomeEscalate))
	item := intake(t, f, packet("requeue-after-find"))
	id := item.ID + ":delivery:0"
	f.router.deliverErr["operator"] = types.ErrTransient
	tick(t, f)
	f.clock.Advance(30 * time.Second)
	f.router.deliverErr["operator"] = types.ErrUncertain
	f.router.findErr = map[string]error{"operator": types.ErrTransient}
	tick(t, f)
	if len(f.router.delivered) != 2 || f.router.delivered[0].request.CheckDuplicate || f.router.delivered[1].request.CheckDuplicate || f.router.finds != 1 {
		t.Fatalf("expected two sends without duplicate check and one failed Find, sends=%+v finds=%d", f.router.delivered, f.router.finds)
	}
	f.router.findErr = nil
	f.clock.Advance(2 * time.Minute)
	tick(t, f)
	d, err := f.db.GetDelivery(t.Context(), id)
	if err != nil || d.Status != types.DeliveryPending || d.Attempts != 2 || d.NextRetryAt == nil || !d.NextRetryAt.Equal(f.clock.Now().Add(5*time.Minute)) || f.router.finds != 2 {
		t.Fatalf("expected requeue after empty Find, delivery=%+v err=%v finds=%d", d, err, f.router.finds)
	}
	delete(f.router.deliverErr, "operator")
	f.clock.Advance(5 * time.Minute)
	tick(t, f)
	if len(f.router.delivered) != 3 || f.router.delivered[2].request.CheckDuplicate || f.router.finds != 2 {
		t.Fatalf("expected resend, sends=%d finds=%d", len(f.router.delivered), f.router.finds)
	}
}

func TestTransientRetryDoesNotBlockLongT3Thread(t *testing.T) {
	options := cfg()
	options.Channels = map[string]config.ChannelConfig{"operator": {Driver: "t3"}}
	f := setup(t, t.TempDir(), options, judgment(types.OutcomeEscalate))
	env := packet("transient-retry-long-t3")
	env.Subject = &types.Subject{Key: "long-thread"}
	item := intake(t, f, env)
	f.router.deliverErr["operator"] = types.ErrTransient
	tick(t, f)
	delete(f.router.deliverErr, "operator")
	f.clock.Advance(30 * time.Second)
	tick(t, f)
	d, err := f.db.GetDelivery(t.Context(), item.ID+":delivery:0")
	if err != nil || d.Status != types.DeliveryDelivered || len(f.router.delivered) != 2 || f.router.finds != 0 {
		t.Fatalf("delivery=%+v err=%v sends=%d finds=%d", d, err, len(f.router.delivered), f.router.finds)
	}
	if f.router.delivered[0].request.CheckDuplicate || f.router.delivered[1].request.CheckDuplicate {
		t.Fatalf("transient retry must not set CheckDuplicate: %+v", f.router.delivered)
	}
}

func TestDeafPeerWaitsForFailedFind(t *testing.T) {
	options := cfg()
	options.Projects["default"].Routes[0].Chain = []string{"operator", "other"}
	f := setup(t, t.TempDir(), options, judgment(types.OutcomeEscalate))
	item := intake(t, f, packet("deaf-after-find"))
	f.router.deliverErr["operator"] = types.ErrUncertain
	f.router.findErr = map[string]error{"operator": types.ErrTransient}
	tick(t, f)
	var err error
	f.engine, err = engine.New(f.db, judgment(types.OutcomeEscalate), deafRouter{f.router}, engine.Options{Config: options, Clock: f.clock})
	if err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(time.Second)
	tick(t, f)
	d, err := f.db.GetDelivery(t.Context(), item.ID+":delivery:0")
	if err != nil || d.Status != types.DeliveryPending || d.NextRetryAt == nil || len(f.router.delivered) != 1 || f.router.finds != 1 {
		t.Fatalf("expected unresolved send to wait, delivery=%+v err=%v sends=%d finds=%d", d, err, len(f.router.delivered), f.router.finds)
	}
	f.router.findErr = nil
	f.router.findHandle = map[string]string{"operator": "original"}
	f.clock.Advance(30 * time.Second)
	tick(t, f)
	d, err = f.db.GetDelivery(t.Context(), d.DeliveryID)
	if err != nil || d.Status != types.DeliveryDelivered || d.Handle != "original" || len(f.router.delivered) != 1 {
		t.Fatalf("expected original delivery, delivery=%+v err=%v sends=%d", d, err, len(f.router.delivered))
	}
}

func TestPermanentFindFailureDuringWithdrawalPreservesPendingWithdrawal(t *testing.T) {
	options := cfg()
	options.Channels = map[string]config.ChannelConfig{"operator": {Driver: "t3"}}
	f := setup(t, t.TempDir(), options, judgment(types.OutcomeEscalate))
	env := packet("perm-find-withdraw")
	env.Subject = &types.Subject{Key: "withdraw-subject"}
	item := intake(t, f, env)
	// Register an uncertain delivery with no handle, then close the escalation.
	if _, err := f.db.BeginDelivery(t.Context(), types.Delivery{
		DeliveryID: item.ID + ":delivery:0", EscalationID: item.ID, Channel: "operator",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.Withdraw(t.Context(), item.ID); err != nil {
		t.Fatal(err)
	}
	f.router.findErr = map[string]error{"operator": types.ErrPermanent}
	if err := f.engine.Tick(t.Context()); !errors.Is(err, types.ErrPermanent) {
		t.Fatalf("Tick with permanent Find error = %v, want ErrPermanent", err)
	}
	pending, err := f.db.PendingWithdrawals(t.Context())
	if err != nil || len(pending) != 1 {
		t.Fatalf("PendingWithdrawals after permanent Find = %+v, %v", pending, err)
	}
	f.clock.Advance(time.Second)
	tick(t, f)
	if f.router.finds != 1 {
		t.Fatalf("early withdrawal finds=%d", f.router.finds)
	}
	f.clock.Advance(30 * time.Second)
	if err := f.engine.Tick(t.Context()); !errors.Is(err, types.ErrPermanent) || f.router.finds != 2 {
		t.Fatalf("withdrawal retry finds=%d err=%v", f.router.finds, err)
	}
	del, err := f.db.GetDelivery(t.Context(), item.ID+":delivery:0")
	if err != nil || del.Status == types.DeliveryWithdrawn {
		t.Fatalf("delivery after permanent Find must not be marked withdrawn: %+v, %v", del, err)
	}
	f.router.findErr = nil
	f.clock.Advance(30 * time.Second)
	tick(t, f)
	if f.router.finds != 3 || f.router.lastFind.Options["subject_key"] != env.Subject.Key {
		t.Fatalf("withdrawal Find missing subject: %+v", f.router.lastFind)
	}
	if _, err := f.db.GetKV(t.Context(), "withdraw-find-after:"+del.DeliveryID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("withdrawal backoff still present: %v", err)
	}
}

func TestCallbackTimeoutKillsProcessGroup(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "cb-child-survived")
	script := filepath.Join(dir, "slow-cb.sh")
	body := "#!/bin/sh\n(sleep 0.6 && touch \"$1\") &\nwait\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	options := cfg()
	f := setup(t, dir, options, judgment(types.OutcomeAutoAnswer))
	var err error
	f.engine, err = engine.New(f.db, judgment(types.OutcomeAutoAnswer), f.router, engine.Options{
		Config:          options,
		Clock:           f.clock,
		CallbackTimeout: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	env := packet("cb-timeout")
	env.Callback = &types.CallbackSpec{Type: "exec", Argv: []string{script, marker}}
	item := intake(t, f, env)
	tick(t, f)

	cb, err := f.db.GetCallback(t.Context(), item.ID+":closed")
	if err != nil || cb.Status != types.CallbackPending || cb.Attempts != 1 {
		t.Fatalf("callback after timeout = %+v, %v", cb, err)
	}
	time.Sleep(650 * time.Millisecond)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("callback background child survived timeout: %v", err)
	}
}

func TestShadowAuditStripsPreferredHandleAndSkipsEmptyArgv(t *testing.T) {
	dir := t.TempDir()
	options := cfg()
	options.Judge.ShadowAuditRate = 1
	options.Judge.ShadowAuditCmd = []string{""}
	f := setup(t, dir, options, judgment(types.OutcomeAutoAnswer))
	var err error
	f.engine, err = engine.New(f.db, judgment(types.OutcomeAutoAnswer), f.router, engine.Options{
		Config:   options,
		Clock:    f.clock,
		StateDir: dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	env := packet("shadow-strip")
	env.PreferredHandle = "private-thread-handle"
	env.Callback = &types.CallbackSpec{Type: "exec", Argv: []string{"/bin/true"}}
	intake(t, f, env)
	tick(t, f)

	raw, err := os.ReadFile(filepath.Join(dir, engine.ShadowAuditFile))
	if err != nil {
		t.Fatal(err)
	}
	var rec engine.ShadowAuditRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Envelope.PreferredHandle != "" || rec.Envelope.Callback != nil {
		t.Fatalf("shadow audit leaked private routing details: %+v", rec.Envelope)
	}
}

func TestHandoffStaleSkipsWithdrawnStaleChannelAndRouteSkipsWithdrawnPrimary(t *testing.T) {
	options := cfg()
	options.Channels = map[string]config.ChannelConfig{
		"operator": {Home: "*", StaleAfter: "1h", StaleChain: []string{"stale1", "stale2"}},
		"stale1":   {Home: "*"},
		"stale2":   {Home: "*"},
	}
	f := setup(t, t.TempDir(), options, judgment(types.OutcomeEscalate))
	item := intake(t, f, packet("stale-withdrawn-hop"))
	tick(t, f)

	// Mark stale1 already withdrawn; handoffStale must skip it and deliver on stale2.
	if _, err := f.db.BeginDelivery(t.Context(), types.Delivery{
		DeliveryID: item.ID + ":stale:operator:0", EscalationID: item.ID, Channel: "stale1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.MarkDeliveryWithdrawn(t.Context(), item.ID+":stale:operator:0"); err != nil {
		t.Fatal(err)
	}

	f.clock.Advance(2 * time.Hour)
	tick(t, f)
	d2, err := f.db.GetDelivery(t.Context(), item.ID+":stale:operator:1")
	if err != nil || d2.Status != types.DeliveryDelivered {
		t.Fatalf("stale2 delivery = %+v, %v", d2, err)
	}
	d0, err := f.db.GetDelivery(t.Context(), item.ID+":delivery:0")
	if err != nil || d0.Status != types.DeliveryWithdrawn {
		t.Fatalf("primary delivery should be withdrawn = %+v, %v", d0, err)
	}

	// If a later handoff leaves the escalation deferred, route() must not try
	// to re-send the already-withdrawn primary delivery.
	deliveredBefore := len(f.router.delivered)
	if err := f.db.RecordDelivery(t.Context(), types.Delivery{
		DeliveryID: item.ID + ":stale:operator:1", EscalationID: item.ID, Channel: "stale2",
		Status: types.DeliveryDeferred,
	}); err != nil {
		t.Fatal(err)
	}
	tick(t, f)
	if len(f.router.delivered) != deliveredBefore {
		t.Fatalf("route resent after primary delivery was withdrawn: %+v", f.router.delivered[deliveredBefore:])
	}
}

type timeoutOpenCountDriver struct {
	deliverCalls int
	findCalls    int
}

func (d *timeoutOpenCountDriver) Deliver(context.Context, types.DeliverRequest) (types.DeliverResponse, error) {
	d.deliverCalls++
	return types.DeliverResponse{Status: types.DeliveryDelivered, Handle: "unexpected"}, nil
}

func (d *timeoutOpenCountDriver) Find(context.Context, types.FindRequest) (types.FindResponse, error) {
	d.findCalls++
	return types.FindResponse{}, nil
}

func (d *timeoutOpenCountDriver) Withdraw(context.Context, types.WithdrawRequest) error { return nil }

func (d *timeoutOpenCountDriver) OpenCount(ctx context.Context, _ types.OpenCountRequest) (types.OpenCountResponse, error) {
	<-ctx.Done()
	return types.OpenCountResponse{}, fmt.Errorf("%w: open_count: %w", types.ErrTransient, ctx.Err())
}

func (d *timeoutOpenCountDriver) Poll(context.Context, types.PollRequest) (types.PollResponse, error) {
	return types.PollResponse{}, nil
}

func TestOpenCountDeadlineIsTransientNotUncertain(t *testing.T) {
	options := cfg()
	options.Channels = map[string]config.ChannelConfig{
		"operator": {Home: "*", MaxOpen: 1, AckTimeout: "20ms"},
		"alert":    {Home: "*"},
	}
	clock := types.NewFakeClock(testTime)
	dir := t.TempDir()
	db, err := store.Open(t.Context(), store.Options{
		DataDir: dir, CorpusDir: filepath.Join(dir, "corpus"), Node: "node", Clock: clock,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	drv := &timeoutOpenCountDriver{}
	local := router.NewLocal("node", options, map[string]types.Driver{"operator": drv}, db, clock)
	eng, err := engine.New(db, judgment(types.OutcomeEscalate), localRouter{local}, engine.Options{
		Config: options, Clock: clock, StateDir: dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := eng.Intake(t.Context(), packet("open-count-timeout"))
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Tick(t.Context()); err != nil {
		t.Fatalf("Tick = %v", err)
	}
	if drv.deliverCalls != 0 {
		t.Fatalf("Deliver calls = %d, want 0", drv.deliverCalls)
	}
	if drv.findCalls != 0 {
		t.Fatalf("Find calls = %d, want 0 (transient OpenCount timeout must not reconcile)", drv.findCalls)
	}
	d, err := db.GetDelivery(t.Context(), res.Escalation.ID+":delivery:0")
	if err != nil {
		t.Fatal(err)
	}
	if d.Status != types.DeliveryPending {
		t.Fatalf("delivery status = %s, want pending (not uncertain)", d.Status)
	}
	wantRetry := testTime.Add(30 * time.Second)
	if d.NextRetryAt == nil || !d.NextRetryAt.Equal(wantRetry) {
		t.Fatalf("NextRetryAt = %v, want %v (30s transient backoff, not 10m uncertain hold)", d.NextRetryAt, wantRetry)
	}
}

type closeOnDeliverRouter struct {
	*fakeRouter
	onDeliver func(channel string, req engine.RouteRequest)
}

func (r *closeOnDeliverRouter) Deliver(ctx context.Context, channel string, req engine.RouteRequest) (types.DeliverResponse, error) {
	if r.onDeliver != nil {
		r.onDeliver(channel, req)
	}
	return r.fakeRouter.Deliver(ctx, channel, req)
}

func TestAgeStaleIgnoresConcurrentCloseWithoutNilWrapError(t *testing.T) {
	options := cfg()
	options.Channels = map[string]config.ChannelConfig{
		"operator": {Home: "*", StaleAfter: "1h", StaleChain: []string{"stale1", "stale2"}},
		"stale1":   {Home: "*"},
		"stale2":   {Home: "*"},
	}
	f := setup(t, t.TempDir(), options, judgment(types.OutcomeEscalate))
	item := intake(t, f, packet("stale-concurrent-close"))
	tick(t, f)

	// Simulate an escalation closing concurrently between stale1 failing and
	// stale2 calling BeginDelivery (which returns store.ErrNotFound for a closed escalation).
	f.router.deliverErr["stale1"] = types.ErrPermanent
	hooked := &closeOnDeliverRouter{
		fakeRouter: f.router,
		onDeliver: func(channel string, _ engine.RouteRequest) {
			if channel == "stale1" {
				_, _ = f.db.CloseEscalation(t.Context(), item.ID, types.ClosedInfo{State: types.ClosedWithdrawn, Reason: "concurrent"})
			}
		},
	}
	var err error
	f.engine, err = engine.New(f.db, judgment(types.OutcomeEscalate), hooked, engine.Options{Config: options, Clock: f.clock})
	if err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(2 * time.Hour)
	if err := f.engine.Tick(t.Context()); err != nil {
		t.Fatalf("Tick after concurrent close during stale aging = %v, want nil", err)
	}
}

type cancelCheckingRouter struct {
	*fakeRouter
	withdrawCalls int
	alertCalls    int
}

func (r *cancelCheckingRouter) Withdraw(ctx context.Context, channel string, req types.WithdrawRequest) error {
	r.withdrawCalls++
	return r.fakeRouter.Withdraw(ctx, channel, req)
}

func (r *cancelCheckingRouter) Alert(ctx context.Context, channel string, alert engine.AlertNotification) error {
	r.alertCalls++
	return r.fakeRouter.Alert(ctx, channel, alert)
}

func TestNotifyChainAndRecoverWithdrawalsStopOnCanceledContext(t *testing.T) {
	options := cfg()
	options.Alerts.Chain = []string{"operator", "alert"}
	options.Channels = map[string]config.ChannelConfig{"operator": {Home: "*"}, "alert": {Home: "*"}}
	f := setup(t, t.TempDir(), options, judgment(types.OutcomeEscalate))
	cr := &cancelCheckingRouter{fakeRouter: f.router}
	var err error
	f.engine, err = engine.New(f.db, judgment(types.OutcomeEscalate), cr, engine.Options{
		Config: options, Clock: f.clock, AsyncWithdraw: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	item := intake(t, f, packet("cancel-withdraw"))
	tick(t, f)
	if _, err := f.engine.Withdraw(t.Context(), item.ID); err != nil {
		t.Fatal(err)
	}

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := f.engine.Notify(canceled, engine.AlertNotification{ID: "a1", Condition: "test"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Notify(canceled) = %v, want context.Canceled", err)
	}
	if cr.alertCalls != 0 {
		t.Fatalf("Notify invoked Alert %d times on canceled context, want 0", cr.alertCalls)
	}
	if err := f.engine.Tick(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("Tick(canceled) = %v, want context.Canceled", err)
	}
	if cr.withdrawCalls != 0 {
		t.Fatalf("recoverWithdrawals invoked Withdraw %d times on canceled context, want 0", cr.withdrawCalls)
	}
}
