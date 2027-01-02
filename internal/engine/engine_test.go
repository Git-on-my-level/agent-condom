package engine_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/engine"
	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

var testTime = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

type evaluator func(context.Context, engine.EvaluationRequest) (types.Judged, error)

func (fn evaluator) Evaluate(ctx context.Context, req engine.EvaluationRequest) (types.Judged, error) {
	return fn(ctx, req)
}

type deliveryCall struct {
	channel string
	request engine.RouteRequest
}

type fakeRouter struct {
	delivered    []deliveryCall
	withdrawn    []string
	alerts       []engine.AlertNotification
	alertChans   []string
	deliverErr   map[string]error
	finds        int
	lastFind     types.FindRequest
	findErr      map[string]error
	findHandle   map[string]string
	deferChannel map[string]bool
	alertErr     error
	withdrawErr  error
}

func (r *fakeRouter) Deliver(_ context.Context, channel string, req engine.RouteRequest) (types.DeliverResponse, error) {
	r.delivered = append(r.delivered, deliveryCall{channel, req})
	if err := r.deliverErr[channel]; err != nil {
		return types.DeliverResponse{}, err
	}
	if r.deferChannel[channel] {
		return types.DeliverResponse{Status: types.DeliveryDeferred, DeferredBy: "max_per_24h"}, nil
	}
	return types.DeliverResponse{Status: types.DeliveryDelivered, Handle: "handle-" + req.DeliveryID}, nil
}

func (r *fakeRouter) Find(_ context.Context, channel string, req types.FindRequest) (types.FindResponse, error) {
	r.finds++
	r.lastFind = req
	if handle, ok := r.findHandle[channel]; ok {
		return types.FindResponse{Handle: &handle}, r.findErr[channel]
	}
	return types.FindResponse{}, r.findErr[channel]
}

func (r *fakeRouter) Withdraw(_ context.Context, _ string, req types.WithdrawRequest) error {
	r.withdrawn = append(r.withdrawn, req.Handle)
	return r.withdrawErr
}

func (r *fakeRouter) Alert(_ context.Context, channel string, req engine.AlertNotification) error {
	r.alerts = append(r.alerts, req)
	r.alertChans = append(r.alertChans, channel)
	return r.alertErr
}

func cfg() *config.Config {
	return &config.Config{
		Projects: map[string]config.ProjectConfig{
			"default": {Mode: config.ModeLive, Routes: []config.Route{{Chain: []string{"operator"}}}},
			"shadow":  {Mode: config.ModeShadow},
		},
		Judge:  config.JudgeConfig{ShadowPerDay: 1},
		Alerts: config.AlertsConfig{Chain: []string{"alert"}, RepeatH: 6},
	}
}

type fixture struct {
	db     *store.Store
	engine *engine.Engine
	clock  *types.FakeClock
	router *fakeRouter
}

func setup(t *testing.T, dir string, cfg *config.Config, eval evaluator) fixture {
	t.Helper()
	clock := types.NewFakeClock(testTime)
	db, err := store.Open(t.Context(), store.Options{
		DataDir: dir, CorpusDir: filepath.Join(dir, "corpus"), Node: "node", Clock: clock,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	router := &fakeRouter{deliverErr: make(map[string]error)}
	eng, err := engine.New(db, eval, router, engine.Options{Config: cfg, Clock: clock, StateDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	return fixture{db, eng, clock, router}
}

func judgment(outcome types.Outcome) evaluator {
	return func(context.Context, engine.EvaluationRequest) (types.Judged, error) {
		return types.Judged{Outcome: outcome, Decision: "Full answer text", Classes: []string{"example"}}, nil
	}
}

func packet(key string) types.Envelope {
	return types.Envelope{Project: "default", IdempotencyKey: key, Question: "Proceed with the example?"}
}

func TestPermanentFindFailureAdvancesToLocalFallback(t *testing.T) {
	options := cfg()
	options.Projects["default"].Routes[0].Chain = []string{"unavailable", "operator"}
	f := setup(t, t.TempDir(), options, judgment(types.OutcomeEscalate))
	f.router.findErr = map[string]error{"unavailable": types.ErrPermanent}
	item := intake(t, f, packet("interrupted-delivery"))
	if _, err := f.db.BeginDelivery(t.Context(), types.Delivery{
		DeliveryID: item.ID + ":delivery:0", EscalationID: item.ID, Channel: "unavailable",
	}); err != nil {
		t.Fatal(err)
	}

	if err := f.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(f.router.delivered) != 1 || f.router.delivered[0].channel != "operator" {
		t.Fatalf("expected local fallback delivery, got %+v", f.router.delivered)
	}
}

func intake(t *testing.T, f fixture, env types.Envelope) types.Escalation {
	t.Helper()
	result, err := f.engine.Intake(t.Context(), env)
	if err != nil || !result.Created {
		t.Fatalf("intake: %+v, %v", result, err)
	}
	return result.Escalation
}

func tick(t *testing.T, f fixture) {
	t.Helper()
	if err := f.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func escalation(t *testing.T, f fixture, id string) types.Escalation {
	t.Helper()
	result, err := f.db.GetEscalation(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func assertClosed(t *testing.T, f fixture, id string, state types.ClosedState) types.ClosedInfo {
	t.Helper()
	item := escalation(t, f, id)
	if item.State != types.StateClosed || item.Closed == nil || item.Closed.State != state {
		t.Fatalf("expected %s, got %+v", state, item)
	}
	return *item.Closed
}

func TestIndependentApprovalBypassesEvaluatorAndPreservesOperatorMode(t *testing.T) {
	for _, mode := range []string{config.ModeLive, config.ModeShadow, config.ModeOff} {
		t.Run(string(mode), func(t *testing.T) {
			options := cfg()
			project := options.Projects["default"]
			project.Mode = mode
			options.Projects["default"] = project
			f := setup(t, t.TempDir(), options, func(context.Context, engine.EvaluationRequest) (types.Judged, error) {
				t.Fatal("mandatory approval invoked evaluator")
				return types.Judged{}, nil
			})
			env := packet("independent-approval")
			env.ApprovalRequirement = "A separate human response is required for this sample."
			item := intake(t, f, env)
			tick(t, f)
			if mode != config.ModeLive {
				assertClosed(t, f, item.ID, types.ClosedShadowed)
				if len(f.router.delivered) != 0 {
					t.Fatal("mandatory ask promoted operator mode")
				}
				return
			}
			got := escalation(t, f, item.ID)
			if got.Closed != nil || got.Judged.Outcome != types.OutcomeEscalate || got.Judged.Urgency != types.UrgencyBlocking || len(f.router.delivered) != 1 {
				t.Fatalf("mandatory ask was not delivered: %+v", got)
			}
		})
	}
}

func TestIntakeIdempotencyAndLimits(t *testing.T) {
	f := setup(t, t.TempDir(), cfg(), judgment(types.OutcomeAutoAnswer))
	body := `{"idempotency_key":"one","project":"default","question":"Proceed?","evidence":{"b":2,"a":1}}`
	first, err := f.engine.IntakeJSON(t.Context(), strings.NewReader(body))
	if err != nil || !first.Created || first.Escalation.State != types.StateReceived {
		t.Fatalf("intake: %+v, %v", first, err)
	}
	tick(t, f)
	reordered := ` { "project":"default", "evidence":{"a":1,"b":2},"question":"Proceed?","idempotency_key":"one" }`
	again, err := f.engine.IntakeJSON(t.Context(), strings.NewReader(reordered))
	if err != nil || again.Created || again.Escalation.ID != first.Escalation.ID || again.Escalation.Closed.Text != "Full answer text" {
		t.Fatalf("idempotent retry (200): %+v, %v", again, err)
	}
	conflict := strings.Replace(body, "Proceed?", "Stop?", 1)
	if _, err := f.engine.IntakeJSON(t.Context(), strings.NewReader(conflict)); !errors.Is(err, store.ErrIdempotencyConflict) {
		t.Fatalf("conflicting retry (409): %v", err)
	}
	if _, err := f.engine.IntakeJSON(t.Context(), strings.NewReader(body+strings.Repeat(" ", types.MaxEnvelopeBytes))); !errors.Is(err, types.ErrEnvelopeTooLarge) {
		t.Fatalf("oversized body (413): %v", err)
	}
	env := packet("big")
	env.Question = strings.Repeat("x", types.MaxQuestionBytes+1)
	if _, err := f.engine.Intake(t.Context(), env); !errors.Is(err, types.ErrEnvelopeTooLarge) {
		t.Fatalf("oversized question (413): %v", err)
	}
	env = packet("unknown")
	env.Project = "unknown"
	if _, err := f.engine.Intake(t.Context(), env); !errors.Is(err, engine.ErrUnknownProject) {
		t.Fatalf("unknown project: %v", err)
	}
	env.Project, env.IdempotencyKey = "shadow", "one"
	intake(t, f, env)

	report, err := f.db.Report(t.Context(), testTime)
	if err != nil || report.IntakeByMode[config.ModeLive] != 1 || len(report.AutoAnswers) != 1 || report.Outcomes[types.ClosedAutoAnswered] != 1 {
		t.Fatalf("report = %+v, %v", report, err)
	}
	status, err := f.db.Status(t.Context())
	if err != nil || status.Stock[types.StateClosed] != 1 || status.Stock[types.StateReceived] != 1 {
		t.Fatalf("status = %+v, %v", status, err)
	}
}

func TestQueuePriorityAndModeResolution(t *testing.T) {
	settings := cfg()
	no := false
	project := settings.Projects["default"]
	project.Routes = append([]config.Route{{Kind: "review", Judge: &no, Chain: []string{"operator"}}}, project.Routes...)
	settings.Projects["default"] = project
	var evaluated []string
	f := setup(t, t.TempDir(), settings, func(ctx context.Context, req engine.EvaluationRequest) (types.Judged, error) {
		evaluated = append(evaluated, req.Escalation.IdempotencyKey)
		return judgment(types.OutcomeEscalate)(ctx, req)
	})
	// Same timestamp tests stable FIFO when deadline and priority tie.
	intake(t, f, packet("fifo-first"))
	intake(t, f, packet("fifo-second"))
	future := testTime.Add(time.Hour)
	later := packet("later")
	later.Deadline = &future
	intake(t, f, later)
	soon := testTime.Add(time.Minute)
	urgent := packet("urgent")
	urgent.Deadline = &soon
	intake(t, f, urgent)
	p0 := packet("p0")
	p0.P0 = true
	intake(t, f, p0)
	human := packet("human-only")
	human.Kind = "review"
	intake(t, f, human)
	if err := f.db.SetKV(t.Context(), "mode:default", "garbled"); err != nil {
		t.Fatal(err)
	}
	first := intake(t, f, packet("shadow-first"))
	second := intake(t, f, packet("shadow-capped"))
	if err := f.db.SetKV(t.Context(), "mode:default", config.ModeOff); err != nil {
		t.Fatal(err)
	}
	off := intake(t, f, packet("off"))
	tick(t, f)
	var delivered []string
	for _, call := range f.router.delivered {
		delivered = append(delivered, call.request.Envelope.IdempotencyKey)
	}
	want := []string{"p0", "human-only", "urgent", "later", "fifo-first", "fifo-second"}
	if !slices.Equal(delivered, want) {
		t.Fatalf("delivery order %v, want %v", delivered, want)
	}
	want = []string{"p0", "urgent", "later", "fifo-first", "fifo-second", "shadow-first"}
	if !slices.Equal(evaluated, want) {
		t.Fatalf("evaluations %v, want %v", evaluated, want)
	}
	assertClosed(t, f, first.ID, types.ClosedShadowed)
	if got := assertClosed(t, f, second.ID, types.ClosedShadowed); got.Reason != "daily shadow budget exhausted" {
		t.Fatalf("uncapped shadow: %+v", got)
	}
	if got := assertClosed(t, f, off.ID, types.ClosedShadowed); got.Reason != "mode is off" {
		t.Fatalf("off receipt: %+v", got)
	}
	// Shadow reservations do not prevent later live judgments.
	if err := f.db.SetKV(t.Context(), "mode:default", config.ModeLive); err != nil {
		t.Fatal(err)
	}
	intake(t, f, packet("post-budget-live"))
	tick(t, f)
	if evaluated[len(evaluated)-1] != "post-budget-live" {
		t.Fatal(evaluated)
	}
	f.clock.Advance(24 * time.Hour)
	env := packet("next-utc-day")
	env.Project = "shadow"
	intake(t, f, env)
	tick(t, f)
	if evaluated[len(evaluated)-1] != "next-utc-day" {
		t.Fatal(evaluated)
	}
}

func TestBounceLoop(t *testing.T) {
	f := setup(t, t.TempDir(), cfg(), judgment(types.OutcomeBounce))
	env := packet("unused")
	env.Subject = &types.Subject{Key: "subject"}
	env.Asker = &types.Asker{ID: "agent", Kind: "agent"}
	for i := range 2 {
		env.IdempotencyKey = fmt.Sprintf("bounce-%d", i)
		item := intake(t, f, env)
		tick(t, f)
		assertClosed(t, f, item.ID, types.ClosedBounced)
	}
	env.IdempotencyKey = "third"
	env.Callback = &types.CallbackSpec{Type: types.CallbackExec, Argv: []string{"/bin/sh", "-c", "exit 1"}}
	third := intake(t, f, env)
	f.router.deliverErr["alert"] = types.ErrPermanent
	if err := f.engine.Tick(t.Context()); err == nil {
		t.Fatal("expected failed alert delivery")
	}
	if item := escalation(t, f, third.ID); item.Closed != nil {
		t.Fatalf("loop alert closed early: %+v", item.Closed)
	}
	delete(f.router.deliverErr, "alert")
	tick(t, f)
	if len(f.router.delivered) != 2 || f.router.delivered[1].channel != "alert" ||
		f.router.delivered[1].request.AlertCondition != "bounce_loop" ||
		escalation(t, f, third.ID).State != types.StateDelivered {
		t.Fatalf("expected a retry on alert chain: %+v", f.router.delivered)
	}
	if callbacks, err := f.db.ListCallbacks(t.Context()); err != nil || len(callbacks) != 0 {
		t.Fatalf("loop woke asker: %+v, %v", callbacks, err)
	}
	f.clock.Advance(24 * time.Hour)
	env.IdempotencyKey, env.Callback = "new-window", nil
	fourth := intake(t, f, env)
	tick(t, f)
	assertClosed(t, f, fourth.ID, types.ClosedBounced)
}

func TestUndeliverableAlertRetryKeepsOpen(t *testing.T) {
	f := setup(t, t.TempDir(), cfg(), judgment(types.OutcomeEscalate))
	f.router.deliverErr["operator"] = types.ErrPermanent
	f.router.alertErr = errors.New("alerts offline")
	env := packet("undeliverable")
	env.Evidence = map[string]any{"summary": "full packet"}
	item := intake(t, f, env)
	if err := f.engine.Tick(t.Context()); err == nil {
		t.Fatal("expected alert error")
	}
	if got := escalation(t, f, item.ID).State; got != types.StateRouting {
		t.Fatalf("state after failed alert = %s", got)
	}
	f.router.alertErr = nil
	tick(t, f)
	assertClosed(t, f, item.ID, types.ClosedUndeliverable)
	if a := f.router.alerts; len(a) != 2 || a[0].ID != a[1].ID || a[1].Packet.Envelope.Evidence["summary"] != "full packet" ||
		a[1].Packet.Judged.Outcome != types.OutcomeEscalate || len(f.router.delivered) != 1 {
		t.Fatalf("delivery calls = %+v, alerts = %+v", f.router.delivered, a)
	}
}

func TestDeadlineAndDefaultExpiry(t *testing.T) {
	f := setup(t, t.TempDir(), cfg(), judgment(types.OutcomeEscalate))
	deadline := testTime.Add(time.Hour)
	env := packet("deadline")
	env.Deadline = &deadline
	env.Callback = &types.CallbackSpec{Type: types.CallbackExec, Argv: []string{"/bin/sh", "-c", "exit 0"}}
	withDeadline := intake(t, f, env)
	env.IdempotencyKey, env.Deadline = "no-deadline", nil
	noDeadline := intake(t, f, env)
	tick(t, f)
	f.clock.Set(deadline.Add(24*time.Hour - time.Nanosecond))
	tick(t, f)
	if escalation(t, f, withDeadline.ID).State != types.StateDelivered {
		t.Fatal("expiration one nanosecond too early")
	}
	f.clock.Advance(time.Nanosecond)
	tick(t, f)
	assertClosed(t, f, withDeadline.ID, types.ClosedExpired)
	if escalation(t, f, noDeadline.ID).State != types.StateDelivered {
		t.Fatal("default expired ahead of its seven day window")
	}
	f.clock.Set(testTime.Add(7 * 24 * time.Hour))
	tick(t, f)
	assertClosed(t, f, noDeadline.ID, types.ClosedExpired)
	if len(f.router.withdrawn) != 2 {
		t.Fatalf("withdrawals: %v", f.router.withdrawn)
	}
	callbacks, err := f.db.ListCallbacks(t.Context())
	if err != nil || len(callbacks) != 2 || callbacks[0].Status != types.CallbackDone || callbacks[1].Status != types.CallbackDone {
		t.Fatalf("expiry callbacks: %+v %v", callbacks, err)
	}
}

func TestWithdrawSupersedeAndRetryWithdrawal(t *testing.T) {
	f := setup(t, t.TempDir(), cfg(), judgment(types.OutcomeEscalate))
	env := packet("first")
	env.Callback = &types.CallbackSpec{Type: types.CallbackExec, Argv: []string{"/bin/sh", "-c", "exit 0"}}
	first := intake(t, f, env)
	tick(t, f)

	env.IdempotencyKey, env.Supersedes = "second", "first"
	f.router.withdrawErr = types.ErrTransient
	second := intake(t, f, env)
	assertClosed(t, f, first.ID, types.ClosedWithdrawn)
	if len(f.router.withdrawn) != 1 {
		t.Fatalf("supersede attempted %v", f.router.withdrawn)
	}
	f.router.withdrawErr = nil
	f.clock.Advance(30 * time.Second)
	tick(t, f)
	if len(f.router.withdrawn) != 2 || f.router.withdrawn[0] != f.router.withdrawn[1] {
		t.Fatalf("failed withdrawal not retried: %v", f.router.withdrawn)
	}
	env.IdempotencyKey, env.Supersedes = "third", second.ID
	third := intake(t, f, env)
	assertClosed(t, f, second.ID, types.ClosedWithdrawn)
	tick(t, f)
	if _, err := f.engine.Withdraw(t.Context(), third.ID); err != nil {
		t.Fatal(err)
	}
	assertClosed(t, f, third.ID, types.ClosedWithdrawn)
	if len(f.router.withdrawn) != 4 {
		t.Fatalf("withdraw calls: %v", f.router.withdrawn)
	}
	callbacks, err := f.db.ListCallbacks(t.Context())
	if err != nil || len(callbacks) != 0 {
		t.Fatalf("unexpected callbacks: %+v, %v", callbacks, err)
	}
}

func TestWithdrawalBackoffSurvivesRestartAndStops(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	f := setup(t, dir, cfg(), judgment(types.OutcomeEscalate))
	item := intake(t, f, packet("retry-withdraw"))
	tick(t, f)
	id := f.router.delivered[0].request.DeliveryID
	f.router.withdrawErr = fmt.Errorf("%w: exec withdraw exited 10", types.ErrTransient)
	if _, err := f.engine.Withdraw(ctx, item.ID); err != nil || len(f.router.withdrawn) != 1 {
		t.Fatalf("first withdrawal = %v, err = %v", f.router.withdrawn, err)
	}
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	f = setup(t, dir, cfg(), judgment(types.OutcomeEscalate))
	f.router.withdrawErr = types.ErrUncertain
	delays := []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute}
	for attempt := 1; attempt < 12; attempt++ {
		delay := time.Hour
		if attempt <= len(delays) {
			delay = delays[attempt-1]
		}
		d, err := f.db.GetDelivery(ctx, id)
		if err != nil || d.Attempts != attempt || d.NextRetryAt == nil || !d.NextRetryAt.Equal(f.clock.Now().Add(delay)) {
			t.Fatalf("after attempt %d: delivery = %+v, err = %v", attempt, d, err)
		}
		f.clock.Advance(delay - time.Nanosecond)
		if pending, err := f.db.PendingWithdrawals(ctx); err != nil || len(pending) != 0 {
			t.Fatalf("before deadline: pending = %+v, err = %v", pending, err)
		}
		tick(t, f)
		if len(f.router.withdrawn) != attempt-1 {
			t.Fatalf("early retry after attempt %d: %v", attempt, f.router.withdrawn)
		}
		f.clock.Advance(time.Nanosecond)
		tick(t, f)
		if len(f.router.withdrawn) != attempt {
			t.Fatalf("expected retry at deadline after attempt %d: %v", attempt, f.router.withdrawn)
		}
		f.router.withdrawErr = errors.New("unclassified withdrawal failure")
	}
	f.clock.Advance(24 * time.Hour)
	tick(t, f)
	d, err := f.db.GetDelivery(ctx, id)
	if err != nil || d.Status != types.DeliveryWithdrawn || d.NextRetryAt != nil || d.Attempts != 12 || len(f.router.withdrawn) != 11 {
		t.Fatalf("after exhaustion: delivery = %+v, retries = %v, err = %v", d, f.router.withdrawn, err)
	}
}

func TestWithdrawalRetryKeepsRecoveredHandle(t *testing.T) {
	f := setup(t, t.TempDir(), cfg(), judgment(types.OutcomeEscalate))
	item := intake(t, f, packet("recover-withdraw"))
	d := types.Delivery{DeliveryID: item.ID + ":delivery:0", EscalationID: item.ID, Channel: "operator"}
	if _, err := f.db.BeginDelivery(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.Withdraw(t.Context(), item.ID); err != nil {
		t.Fatal(err)
	}
	f.router.findHandle = map[string]string{"operator": "recovered"}
	f.router.withdrawErr = types.ErrTransient
	tick(t, f)
	f.router.findHandle, f.router.withdrawErr = nil, nil
	f.clock.Advance(30 * time.Second)
	tick(t, f)
	if !slices.Equal(f.router.withdrawn, []string{"recovered", "recovered"}) {
		t.Fatalf("withdrawals = %v", f.router.withdrawn)
	}
}

func TestUncertainDeliveryWithdrawsImmediatelyWithoutWaitingForSendDeadline(t *testing.T) {
	f := setup(t, t.TempDir(), cfg(), judgment(types.OutcomeEscalate))
	f.router.deliverErr = map[string]error{"operator": types.ErrUncertain}
	item := intake(t, f, packet("uncertain-withdraw"))
	tick(t, f)

	d, err := f.db.GetDelivery(t.Context(), item.ID+":delivery:0")
	if err != nil || d.Status != types.DeliveryUncertain || d.Handle != "" || d.NextRetryAt == nil {
		t.Fatalf("expected uncertain delivery with send deadline: %+v, %v", d, err)
	}
	if _, err := f.engine.Withdraw(t.Context(), item.ID); err != nil {
		t.Fatal(err)
	}
	// Must reconcile via Find and withdraw immediately without advancing the clock past the 10m send deadline.
	f.router.findHandle = map[string]string{"operator": "remote-uncertain-handle"}
	tick(t, f)
	if !slices.Equal(f.router.withdrawn, []string{"remote-uncertain-handle"}) {
		t.Fatalf("expected immediate withdrawal of uncertain delivery, got %v", f.router.withdrawn)
	}
	d, err = f.db.GetDelivery(t.Context(), item.ID+":delivery:0")
	if err != nil || d.Status != types.DeliveryWithdrawn {
		t.Fatalf("expected withdrawn delivery: %+v, %v", d, err)
	}
}

func TestResolveTokenFirstAnswerWinsAndRemember(t *testing.T) {
	var injected []types.Precedent
	f := setup(t, t.TempDir(), cfg(), func(ctx context.Context, req engine.EvaluationRequest) (types.Judged, error) {
		injected = req.Precedents
		return judgment(types.OutcomeEscalate)(ctx, req)
	})
	item := intake(t, f, packet("resolve"))
	tick(t, f)
	first := f.router.delivered[0].request
	sibling := types.Delivery{DeliveryID: "sibling", EscalationID: item.ID, Channel: "second-surface", ChainIndex: 1}
	otherToken, err := f.db.BeginDelivery(t.Context(), sibling)
	if err != nil {
		t.Fatal(err)
	}
	sibling.Status, sibling.Handle = types.DeliveryDelivered, "sibling-handle"
	if err := f.db.RecordDelivery(t.Context(), sibling); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []store.Resolution{
		{Text: "No token"},
		{Token: "wrong", Text: "Bad token"},
		{Token: first.AnswerToken, DeliveryID: sibling.DeliveryID, Text: "Token for another delivery"},
	} {
		if _, err := f.engine.Resolve(t.Context(), item.ID, bad); !errors.Is(err, store.ErrInvalidToken) {
			t.Fatalf("invalid token result: %v", err)
		}
	}
	if first.AnswerToken == "" || first.AnswerToken == otherToken {
		t.Fatal("delivery tokens must be unique")
	}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	start := make(chan struct{})
	for _, answer := range []store.Resolution{
		{Token: first.AnswerToken, Choice: "yes", By: "reviewer", Remember: "Use the documented rule", RememberDays: 2},
		{Token: otherToken, Choice: "no", By: "reviewer", Remember: "Use the documented rule", RememberDays: 2},
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := f.engine.Resolve(t.Context(), item.ID, answer)
			results <- err
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	closed := assertClosed(t, f, item.ID, types.ClosedResolved)
	var successes int
	for err := range results {
		if err == nil {
			successes++
			continue
		}
		var decided *store.AlreadyClosedError
		if !errors.As(err, &decided) || decided.Error() != "not applied: already decided on "+closed.Surface {
			t.Fatalf("second answer: %v", err)
		}
	}
	if successes != 1 || len(f.router.withdrawn) != 1 {
		t.Fatalf("first answer wins: successes=%d, withdrawals=%v", successes, f.router.withdrawn)
	}
	if closed.DeliveryID == first.DeliveryID && f.router.withdrawn[0] != sibling.Handle ||
		closed.DeliveryID == sibling.DeliveryID && f.router.withdrawn[0] != "handle-"+first.DeliveryID {
		t.Fatal("winner was withdrawn")
	}
	intake(t, f, packet("uses-remembered"))
	tick(t, f)
	if len(injected) != 1 || injected[0].RuleText != "Use the documented rule" ||
		!slices.Equal(injected[0].Classes, []string{"example"}) {
		t.Fatalf("remembered rules: %+v", injected)
	}
	f.clock.Advance(48 * time.Hour)
	intake(t, f, packet("after-rule-expires"))
	tick(t, f)
	if len(injected) != 0 {
		t.Fatalf("expired rules injected: %+v", injected)
	}
}

func TestCallbackCrashRecovery(t *testing.T) {
	if os.Getenv("ACDM_TEST_CRASH") != "" {
		runCrashHelper(t)
		return
	}
	dir := t.TempDir()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestCallbackCrashRecovery$")
	cmd.Env = append(os.Environ(), "ACDM_TEST_CRASH="+dir)
	err := cmd.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 77 {
		t.Fatalf("crash helper exited before committing: %v", err)
	}
	f := setup(t, dir, cfg(), judgment(types.OutcomeAutoAnswer))
	list, err := f.db.ListCallbacks(t.Context())
	if err != nil || len(list) != 1 || list[0].Status != types.CallbackPending {
		t.Fatalf("recovered outbox: %+v, %v", list, err)
	}
	id := list[0].CallbackID
	assertClosed(t, f, list[0].EscalationID, types.ClosedAutoAnswered)
	tick(t, f)
	tick(t, f)
	data, err := os.ReadFile(filepath.Join(dir, "received.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSpace(data), []byte{'\n'})
	var payload types.CallbackPayload
	if len(lines) != 1 || json.Unmarshal(lines[0], &payload) != nil || payload.CallbackID != id ||
		payload.Escalation.Closed.Text != "Full answer text" {
		t.Fatalf("unexpected callback receipt: %s", data)
	}
}

func runCrashHelper(t *testing.T) {
	dir := os.Getenv("ACDM_TEST_CRASH")
	db, err := store.Open(t.Context(), store.Options{DataDir: dir, Node: "node", Clock: types.NewFakeClock(testTime)})
	if err != nil {
		t.Fatal(err)
	}
	env := packet("crash")
	env.Callback = &types.CallbackSpec{Type: types.CallbackExec,
		Argv: []string{"/bin/sh", "-c", `cat >> "$1"`, "callback", filepath.Join(dir, "received.jsonl")}}
	item, err := db.CreateOrGetEscalation(t.Context(), env, config.ModeLive)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CloseEscalation(t.Context(), item.Escalation.ID,
		types.ClosedInfo{State: types.ClosedAutoAnswered, Text: "Full answer text"}); err != nil {
		t.Fatal(err)
	}
	os.Exit(77) // Simulate abrupt termination after commit and before dispatch.
}

func TestCallbackBackoffDeadAlertAndManualRetry(t *testing.T) {
	f := setup(t, t.TempDir(), cfg(), judgment(types.OutcomeAutoAnswer))
	env := packet("retry")
	logPath := filepath.Join(t.TempDir(), "callback-input.jsonl")
	env.Callback = &types.CallbackSpec{
		Type: types.CallbackExec, Argv: []string{"/bin/sh", "-c", `cat >> "$1" && exit 10`, "callback", logPath},
	}
	item := intake(t, f, env)
	id := item.ID + ":closed"
	for i, delay := range []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute, 0} {
		tick(t, f)
		callback, err := f.db.GetCallback(t.Context(), id)
		if err != nil || callback.Attempts != i+1 {
			t.Fatalf("attempt %d: %+v, %v", i+1, callback, err)
		}
		if delay == 0 {
			if callback.Status != types.CallbackDead || callback.NextRetryAt != nil {
				t.Fatalf("expected dead callback: %+v", callback)
			}
			break
		}
		if callback.Status != types.CallbackPending || callback.NextRetryAt == nil || !callback.NextRetryAt.Equal(f.clock.Now().Add(delay)) {
			t.Fatalf("incorrect retry: %+v", callback)
		}
		f.clock.Advance(delay - time.Nanosecond)
		tick(t, f)
		unchanged, err := f.db.GetCallback(t.Context(), id)
		if err != nil || unchanged.Attempts != i+1 {
			t.Fatalf("early retry: %+v, %v", unchanged, err)
		}
		f.clock.Advance(time.Nanosecond)
	}
	if alerts := f.router.alerts; len(alerts) != 1 || alerts[0].AnswerText != "Full answer text" || alerts[0].CallbackID != id {
		t.Fatalf("dead callback alert: %+v", alerts)
	}
	log, err := os.ReadFile(logPath)
	if err != nil || bytes.Count(log, []byte(id)) != 5 {
		t.Fatalf("callback ID was not stable across five attempts: %s, %v", log, err)
	}
	tick(t, f)
	if len(f.router.alerts) != 1 {
		t.Fatal("dead callback alert repeated too early")
	}
	f.clock.Advance(6 * time.Hour)
	tick(t, f)
	if len(f.router.alerts) != 2 {
		t.Fatal("dead callback alert did not repeat")
	}
	if err := f.db.RetryCallback(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	tick(t, f)
	callback, err := f.db.GetCallback(t.Context(), id)
	if err != nil || callback.Status != types.CallbackPending || callback.Attempts != 1 {
		t.Fatalf("manual retry: %+v, %v", callback, err)
	}
	if err := f.db.DropCallback(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.GetCallback(t.Context(), id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("dropped callback remains: %v", err)
	}
}

func TestRoutedReceiptAndPermanentCallbackFailure(t *testing.T) {
	f := setup(t, t.TempDir(), cfg(), judgment(types.OutcomeEscalate))
	env := packet("routed")
	env.Callback = &types.CallbackSpec{Type: types.CallbackExec, Argv: []string{"/bin/sh", "-c", "exit 1"}, NotifyRouted: true}
	item := intake(t, f, env)
	f.router.alertErr = types.ErrTransient
	if err := f.engine.Tick(t.Context()); err == nil {
		t.Fatal("expected failed dead callback alert")
	}
	c, err := f.db.GetCallback(t.Context(), item.ID+":routed")
	if err != nil || c.Status != types.CallbackDead || c.Attempts != 1 || c.Payload.Delivery == nil ||
		c.Payload.Delivery.AnswerTokenHash != "" || c.Payload.Escalation.State != types.StateDelivered {
		t.Fatalf("routed callback: %+v, %v", c, err)
	}
	f.router.alertErr = nil
	tick(t, f)
	if len(f.router.alerts) != 2 || f.router.alerts[0].ID != f.router.alerts[1].ID {
		t.Fatalf("dead alert was not retried: %+v", f.router.alerts)
	}
}

func TestDeferredPreservesFailureBudgetAndBreakerAlert(t *testing.T) {
	options := cfg()
	options.Channels = map[string]config.ChannelConfig{"operator": {Driver: "anx"}}
	f := setup(t, t.TempDir(), options, judgment(types.OutcomeEscalate))
	previous := intake(t, f, packet("previous"))
	tick(t, f)
	f.router.deferChannel = map[string]bool{"operator": true}
	env := packet("deferred-budget")
	env.Subject = &types.Subject{Key: "ISSUE-99"}
	item := intake(t, f, env)

	// Six consecutive capacity deferrals must open one breaker alert, not repeat early,
	// and keep delivery failure attempts at 0.
	for i := 0; i < 6; i++ {
		tick(t, f)
	}
	d, err := f.db.GetDelivery(t.Context(), item.ID+":delivery:0")
	if err != nil || d.Status != types.DeliveryDeferred || d.Attempts != 0 {
		t.Fatalf("deferred delivery should not burn failure budget: %+v, %v", d, err)
	}
	if len(f.router.alerts) != 1 || f.router.alerts[0].Condition != store.AlertBreaker || !strings.Contains(f.router.alerts[0].Error, "ISSUE-99") || !strings.Contains(f.router.alerts[0].Error, "max_per_24h") || !strings.Contains(f.router.alerts[0].Error, previous.ID+":delivery:0") {
		t.Fatalf("expected one breaker alert naming subject: %+v", f.router.alerts)
	}

	// Repeats after repeat_h (6h).
	f.clock.Advance(6 * time.Hour)
	tick(t, f)
	if len(f.router.alerts) != 2 {
		t.Fatalf("expected breaker alert repeat after 6h, got %d", len(f.router.alerts))
	}

	// After 6+ deferrals, a first ErrTransient still gets scheduled for retry (not immediately failed).
	f.router.deferChannel["operator"] = false
	f.router.deliverErr = map[string]error{"operator": types.ErrTransient}
	tick(t, f)
	d, err = f.db.GetDelivery(t.Context(), item.ID+":delivery:0")
	if err != nil || d.Status != types.DeliveryPending || d.Attempts != 1 || d.NextRetryAt == nil {
		t.Fatalf("first transient failure after deferrals should retry: %+v, %v", d, err)
	}

	// Once delivered, the breaker alert clears and does not repeat.
	f.router.deliverErr = nil
	f.clock.Advance(time.Minute)
	tick(t, f)
	a, err := f.db.GetAlert(t.Context(), "breaker:operator")
	if err != nil || a.Active {
		t.Fatalf("expected breaker alert cleared after drain: %+v, %v", a, err)
	}
	f.clock.Advance(12 * time.Hour)
	tick(t, f)
	if len(f.router.alerts) != 2 {
		t.Fatalf("cleared breaker alert should not repeat, got %d", len(f.router.alerts))
	}
}
