package engine_test

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/driver"
	"github.com/Git-on-my-level/agent-condom/internal/engine"
	"github.com/Git-on-my-level/agent-condom/internal/router"
	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func TestANXWithdrawalSettlement(t *testing.T) {
	for _, code := range []int{403, 404, 409, 410} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			testANXWithdrawalSettlement(t, code)
		})
	}
}

func testANXWithdrawalSettlement(t *testing.T, code int) {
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

	const handle = `{"ask_id":"a","thread_id":"t"}`
	var withdrawals atomic.Int32
	ch := deskConfig(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/ws/asks/t/withdraw" {
			t.Error(r.URL)
		}
		withdrawals.Add(1)
		w.WriteHeader(code)
	})
	anx, err := driver.NewDriver(ch, driver.Dependencies{})
	if err != nil {
		t.Fatal(err)
	}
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
		clock.Advance(24 * time.Hour)
	}
	delivery, err = db.GetDelivery(ctx, delivery.DeliveryID)
	if err != nil || delivery.Status != types.DeliveryWithdrawn || delivery.NextRetryAt != nil || withdrawals.Load() != 1 {
		t.Fatalf("delivery = %+v, withdrawals = %d, error = %v", delivery, withdrawals.Load(), err)
	}
	if pending, err := db.PendingWithdrawals(ctx); err != nil || len(pending) != 0 {
		t.Fatalf("pending withdrawals = %+v, error = %v", pending, err)
	}
	switch code {
	case 403:
		if strings.Count(logs.String(), "\n") != 1 || !strings.Contains(logs.String(), types.ErrPermanent.Error()) {
			t.Fatalf("expected one permanent failure log, got %q", logs.String())
		}
	case 409:
		if strings.Count(logs.String(), "\n") != 1 || !strings.Contains(logs.String(), strconv.Quote(handle)+`: already resolved elsewhere`) {
			t.Fatalf("expected one settlement log, got %q", logs.String())
		}
	default:
		if logs.Len() != 0 {
			t.Fatalf("unexpected failure for already gone ask: %q", logs.String())
		}
	}
}

func TestANXAskConflictRejectsOnceAndFallsBack(t *testing.T) {
	options := cfg()
	options.Channels = map[string]config.ChannelConfig{"operator": {Driver: "anx", Home: "*"}, "fallback": {Home: "*"}}
	options.Projects["default"].Routes[0].Chain = []string{"operator", "fallback"}
	f := setup(t, t.TempDir(), options, judgment(types.OutcomeEscalate))
	var calls atomic.Int32
	ch := deskConfig(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(409)
	})
	anx, err := driver.NewDriver(ch, driver.Dependencies{})
	if err != nil {
		t.Fatal(err)
	}
	local := router.NewLocal("node", options, map[string]types.Driver{"operator": anx, "fallback": &recordingDriver{}}, f.db, f.clock)
	f.engine, err = engine.New(f.db, judgment(types.OutcomeEscalate), localRouter{local}, engine.Options{Config: options, Clock: f.clock})
	if err != nil {
		t.Fatal(err)
	}
	item := intake(t, f, packet("key-reuse"))
	for range 3 {
		tick(t, f)
		f.clock.Advance(time.Minute)
	}
	first, err := f.db.GetDelivery(t.Context(), item.ID+":delivery:0")
	if err != nil || calls.Load() != 1 || first.Status != types.DeliveryRejected {
		t.Fatalf("calls=%d first=%+v err=%v", calls.Load(), first, err)
	}
	fallback, err := f.db.GetDelivery(t.Context(), item.ID+":delivery:1")
	if err != nil || fallback.Status != types.DeliveryDelivered || escalation(t, f, item.ID).Closed != nil {
		t.Fatalf("expected an open fallback ask, got %+v, err=%v", fallback, err)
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
