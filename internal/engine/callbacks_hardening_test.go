package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func TestExecCallbackMulticaPermanentInputErrorIsNotTransient(t *testing.T) {
	e := &Engine{}
	payload := types.CallbackPayload{
		CallbackID: "esc-1:closed",
		Phase:      types.CallbackPhaseClosed,
		Escalation: types.Escalation{
			ID: "esc-1",
			Envelope: types.Envelope{
				Project:  "default",
				Question: "Ship?",
				Callback: &types.CallbackSpec{Type: "multica"},
			},
		},
	}
	transient, err := e.execCallback(t.Context(), payload)
	if !errors.Is(err, types.ErrPermanent) || transient {
		t.Fatalf("execCallback(multica missing issue) = transient:%v err:%v, want transient=false ErrPermanent", transient, err)
	}
}

type alertCaptureRouter struct {
	alerts []AlertNotification
}

func (r *alertCaptureRouter) Deliver(context.Context, string, RouteRequest) (types.DeliverResponse, error) {
	return types.DeliverResponse{}, nil
}
func (r *alertCaptureRouter) Find(context.Context, string, types.FindRequest) (types.FindResponse, error) {
	return types.FindResponse{}, nil
}
func (r *alertCaptureRouter) Withdraw(context.Context, string, types.WithdrawRequest) error {
	return nil
}
func (r *alertCaptureRouter) Alert(_ context.Context, _ string, alert AlertNotification) error {
	r.alerts = append(r.alerts, alert)
	return nil
}

type noopEval struct{}

func (noopEval) Evaluate(context.Context, EvaluationRequest) (types.Judged, error) {
	return types.Judged{Outcome: types.OutcomeEscalate}, nil
}

func TestBreakerAlertUsesFirstLoadableSampleEscalation(t *testing.T) {
	clock := types.NewFakeClock(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))
	db, err := store.Open(t.Context(), store.Options{Node: "node", DataDir: t.TempDir(), Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cfg := &config.Config{
		Alerts: config.AlertsConfig{Chain: []string{"alert"}, RepeatH: 6},
		Channels: map[string]config.ChannelConfig{
			"operator": {Home: "*", Driver: "inbox"},
			"alert":    {Home: "*", Driver: "inbox"},
		},
	}
	router := &alertCaptureRouter{}
	eng, err := New(db, noopEval{}, router, Options{Config: cfg, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	res, err := db.CreateOrGetEscalationTTL(t.Context(), types.Envelope{
		IdempotencyKey: "breaker-sample", Project: "default", Question: "Ship?",
	}, config.ModeLive, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.OpenAlert(t.Context(), types.AlertRecord{
		ID:        "breaker:operator",
		Condition: store.AlertBreaker,
		RepeatH:   6,
		ObjectIDs: []string{"missing-escalation-id", res.Escalation.ID},
	}); err != nil {
		t.Fatal(err)
	}
	if err := eng.runAlerts(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(router.alerts) != 1 || router.alerts[0].Packet.ID != res.Escalation.ID {
		t.Fatalf("breaker alerts = %+v, want sample ID %q", router.alerts, res.Escalation.ID)
	}
}

type cancelAfterFirstAlertRouter struct {
	alertCaptureRouter
	cancel context.CancelFunc
}

func (r *cancelAfterFirstAlertRouter) Alert(ctx context.Context, ch string, alert AlertNotification) error {
	_ = r.alertCaptureRouter.Alert(ctx, ch, alert)
	if r.cancel != nil {
		r.cancel()
	}
	return nil
}

func TestRunAlertsStopsOnCanceledContext(t *testing.T) {
	clock := types.NewFakeClock(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))
	db, err := store.Open(t.Context(), store.Options{Node: "node", DataDir: t.TempDir(), Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cfg := &config.Config{
		Alerts: config.AlertsConfig{Chain: []string{"alert"}, RepeatH: 6},
		Channels: map[string]config.ChannelConfig{
			"ch1":   {Home: "*", Driver: "inbox"},
			"ch2":   {Home: "*", Driver: "inbox"},
			"alert": {Home: "*", Driver: "inbox"},
		},
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	router := &cancelAfterFirstAlertRouter{cancel: cancel}
	eng, err := New(db, noopEval{}, router, Options{Config: cfg, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range []string{"ch1", "ch2"} {
		if err := db.OpenAlert(t.Context(), types.AlertRecord{
			ID: "breaker:" + ch, Condition: store.AlertBreaker, RepeatH: 6, ObjectIDs: []string{"esc-" + ch},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := eng.runAlerts(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("runAlerts(canceled) = %v, want context.Canceled", err)
	}
	if len(router.alerts) != 1 {
		t.Fatalf("runAlerts sent %d alerts after cancellation, want 1", len(router.alerts))
	}
}

func TestLimitedBufferConcurrentWriteAndString(t *testing.T) {
	var buf limitedBuffer
	var wg sync.WaitGroup
	chunk := []byte(strings.Repeat("x", 512))
	for range 16 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = buf.Write(chunk)
		}()
		go func() {
			defer wg.Done()
			_ = buf.String()
		}()
	}
	wg.Wait()
	if got := len(buf.String()); got != maxShadowAuditOutput {
		t.Fatalf("limitedBuffer len = %d, want %d", got, maxShadowAuditOutput)
	}
}

func TestCallbackSuccessCommittedOnShutdown(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "cb.out")
	clock := types.NewFakeClock(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))
	db, err := store.Open(t.Context(), store.Options{Node: "node", DataDir: dir, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cfg := &config.Config{
		Projects: map[string]config.ProjectConfig{"default": {Mode: config.ModeLive}},
		Alerts:   config.AlertsConfig{Chain: []string{"alert"}, RepeatH: 6},
	}
	eng, err := New(db, noopEval{}, &alertCaptureRouter{}, Options{Config: cfg, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}

	res, err := eng.Intake(t.Context(), types.Envelope{
		IdempotencyKey: "cb-shutdown",
		Project:        "default",
		Question:       "Ship?",
		Callback: &types.CallbackSpec{
			Type: types.CallbackExec,
			Argv: []string{"/bin/sh", "-c", `echo ran >> "$OUT"; exit 0`},
			Env:  map[string]string{"OUT": out},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CloseEscalation(t.Context(), res.Escalation.ID, types.ClosedInfo{
		State: types.ClosedAutoAnswered, Text: "ok",
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	prev := callbackFinished
	callbackFinished = cancel
	t.Cleanup(func() { callbackFinished = prev })

	_ = eng.runCallbacks(ctx)

	cb, err := db.GetCallback(t.Context(), res.Escalation.ID+":closed")
	if err != nil {
		t.Fatal(err)
	}
	if cb.Status != types.CallbackDone || cb.Attempts != 1 {
		t.Fatalf("callback after shutdown = %+v, want done with 1 attempt", cb)
	}

	callbackFinished = nil
	if err := eng.runCallbacks(t.Context()); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 1 || lines[0] != "ran" {
		t.Fatalf("callback output = %q, want single line", raw)
	}
}

func TestAlertSentCommittedOnShutdown(t *testing.T) {
	clock := types.NewFakeClock(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))
	db, err := store.Open(t.Context(), store.Options{Node: "node", DataDir: t.TempDir(), Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cfg := &config.Config{
		Alerts: config.AlertsConfig{Chain: []string{"alert"}, RepeatH: 6},
		Channels: map[string]config.ChannelConfig{
			"ch1":   {Home: "*", Driver: "inbox"},
			"alert": {Home: "*", Driver: "inbox"},
		},
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	router := &cancelAfterFirstAlertRouter{cancel: cancel}
	eng, err := New(db, noopEval{}, router, Options{Config: cfg, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.OpenAlert(t.Context(), types.AlertRecord{
		ID: "breaker:ch1", Condition: store.AlertBreaker, RepeatH: 6, ObjectIDs: []string{"esc-ch1"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := eng.runAlerts(ctx); err != nil {
		t.Fatalf("runAlerts on shutdown = %v, want nil", err)
	}
	due, err := db.DueAlerts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 0 {
		t.Fatalf("expected alert to be marked sent despite shutdown, still due: %+v", due)
	}
	router.cancel = nil
	if err := eng.runAlerts(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(router.alerts) != 1 {
		t.Fatalf("alerts sent = %d, want 1", len(router.alerts))
	}
}
