package engine_test

import (
	"bytes"
	"context"
	"io"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/driver"
	"github.com/Git-on-my-level/agent-condom/internal/engine"
	"github.com/Git-on-my-level/agent-condom/internal/router"
	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func TestANXResolvedConflictSettlesWithdrawal(t *testing.T) {
	options := cfg()
	options.Channels = map[string]config.ChannelConfig{"operator": {Home: "*"}}
	dir := t.TempDir()
	ctx := t.Context()
	clock := types.NewFakeClock(testTime)
	db, err := store.Open(ctx, store.Options{DataDir: dir, CorpusDir: filepath.Join(dir, "corpus"), Node: "node", Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })

	const handle = "event:already-answered"
	var withdrawals int
	anx := driver.NewANXDriver(func(_ context.Context, argv []string, _ io.Reader) ([]byte, error) {
		switch {
		case slices.Equal(argv, []string{"anx", "--json", "ask", "withdraw", handle, "--reason", "withdrawn by requester"}):
			withdrawals++
			return []byte(`{"ok":false,"error":{"code":"conflict","message":"human attention request is already resolved","retryable":true}}`), nil
		default:
			t.Fatalf("unexpected ANX command: %v", argv)
			return nil, nil
		}
	}, time.Second)
	local := router.NewLocal("node", options, map[string]types.Driver{"operator": anx}, db, clock)
	eng, err := engine.New(db, judgment(types.OutcomeEscalate), localRouter{local}, engine.Options{
		Config: options, Clock: clock, AsyncWithdraw: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := eng.Intake(ctx, packet("resolved-elsewhere"))
	if err != nil {
		t.Fatal(err)
	}
	delivery := types.Delivery{DeliveryID: "delivery", EscalationID: result.Escalation.ID, Channel: "operator"}
	if _, err := db.BeginDelivery(ctx, delivery); err != nil {
		t.Fatal(err)
	}
	delivery.Status, delivery.Handle = types.DeliveryDelivered, handle
	if err := db.RecordDelivery(ctx, delivery); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Withdraw(ctx, result.Escalation.ID); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := eng.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		clock.Advance(time.Minute)
	}
	delivery, err = db.GetDelivery(ctx, delivery.DeliveryID)
	if err != nil || delivery.Status != types.DeliveryWithdrawn || withdrawals != 1 {
		t.Fatalf("delivery = %+v, withdrawals = %d, error = %v", delivery, withdrawals, err)
	}
	if strings.Count(logs.String(), "\n") != 1 || !strings.Contains(logs.String(), handle+`": already resolved elsewhere`) {
		t.Fatalf("expected one settlement log, got %q", logs.String())
	}
}

func TestANXAskConflictSettlesOnce(t *testing.T) {
	options := cfg()
	options.Channels = map[string]config.ChannelConfig{"operator": {Driver: "anx", Home: "*"}}
	f := setup(t, t.TempDir(), options, judgment(types.OutcomeEscalate))
	var calls int
	anx := driver.NewANXDriver(func(_ context.Context, args []string, _ io.Reader) ([]byte, error) {
		if args[2] != "ask" || args[3] != "--delivery" {
			t.Fatalf("unexpected call %q", args)
		}
		calls++
		return []byte(`{"ok":false,"error":{"code":"conflict","message":"idempotency key reuse does not match the original request body","retryable":true,"write_sent":true}}`), nil
	}, time.Second)
	local := router.NewLocal("node", options, map[string]types.Driver{"operator": anx}, f.db, f.clock)
	var err error
	f.engine, err = engine.New(f.db, judgment(types.OutcomeEscalate), localRouter{local}, engine.Options{Config: options, Clock: f.clock})
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(prev)
	item := intake(t, f, packet("key-reuse"))
	for range 3 {
		tick(t, f)
		f.clock.Advance(time.Minute)
	}
	closed := assertClosed(t, f, item.ID, types.ClosedAnsweredElsewhere)
	if calls != 1 || strings.Count(logs.String(), "conflict") != 1 || closed.Reason == "" {
		t.Fatalf("calls=%d logs=%q receipt=%+v", calls, logs.String(), closed)
	}
}

func TestGuardOverrideReceipts(t *testing.T) {
	for _, bounce := range []bool{true, false} {
		f := setup(t, t.TempDir(), cfg(), func(context.Context, engine.EvaluationRequest) (types.Judged, error) {
			j := types.Judged{Guard: "review", Classes: []string{"protected"}, Reasoning: "Already authorized", JudgeOutcome: types.OutcomeAutoAnswer, Outcome: types.OutcomeEscalate, Urgency: types.UrgencyBlocking, JudgeRaw: []byte(`{"outcome":"auto_answer","blocking_now":false}`)}
			if bounce {
				j.JudgeOutcome = types.OutcomeEscalate
				j.Outcome = types.OutcomeBounce
				j.Missing = []string{"Include scope"}
				j.JudgeRaw = []byte(`{"outcome":"escalate"}`)
			}
			return j, nil
		})
		item := intake(t, f, packet("guard"))
		tick(t, f)
		if bounce {
			closed := assertClosed(t, f, item.ID, types.ClosedBounced)
			if !strings.Contains(closed.Text, "review (class protected)") || !strings.Contains(closed.Text, "Include scope") {
				t.Fatal(closed)
			}
		} else {
			j := escalation(t, f, item.ID).Judged
			if j.Urgency != types.UrgencyAsync || j.Reasoning != "Already authorized" || j.Override() != "review (class protected)" {
				t.Fatal(j)
			}
		}
	}
}
