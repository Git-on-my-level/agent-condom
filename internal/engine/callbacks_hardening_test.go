package engine

import (
	"context"
	"errors"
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
