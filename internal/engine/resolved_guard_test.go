package engine_test

import (
	"bytes"
	"context"
	"encoding/json"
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
	"github.com/Git-on-my-level/agent-condom/internal/judge"
	"github.com/Git-on-my-level/agent-condom/internal/policy"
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
		case slices.Equal(argv, []string{"anx", "--json", "ask", "withdraw", handle, "--reason", "withdrawn"}):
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

func TestThirdPersonHumanActionDraftIsBounced(t *testing.T) {
	p, err := policy.Load(config.ProjectConfig{Extends: "builtin:swe-ops", Classes: map[string]config.ClassConfig{
		"human_action": {Description: "Requires a human action"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	drafts := []struct {
		draft   string
		classes []string
		want    types.ClosedState
	}{
		{"David should sign the form.", []string{"human_action"}, types.ClosedBounced},
		{"Hold. Have Nik post the acknowledgement.", []string{"human_action"}, types.ClosedBounced},
		{"**Avery Chen** should file the form.", []string{"human_action"}, types.ClosedBounced},
		{"Nik should file the form.", nil, types.ClosedAutoAnswered},
		{"You should sign the form.", []string{"human_action"}, ""},
		{"We need to sign the form.", []string{"human_action"}, ""},
	}
	var evals int
	f := setup(t, t.TempDir(), cfg(), func(_ context.Context, req engine.EvaluationRequest) (types.Judged, error) {
		draft := drafts[evals]
		evals++
		raw, err := json.Marshal(types.JudgeOutput{Outcome: types.OutcomeAutoAnswer, Classes: draft.classes, Decision: draft.draft})
		if err != nil {
			return types.Judged{}, err
		}
		return judge.EvalDeterministic(req.Escalation.Envelope, raw, p, testTime, types.OutcomeEscalate, false)
	})
	for _, draft := range drafts {
		item := intake(t, f, packet(draft.draft))
		tick(t, f)
		got := escalation(t, f, item.ID)
		if draft.want == "" {
			if got.State != types.StateDelivered || got.Judged.Outcome != types.OutcomeEscalate ||
				got.Judged.Guard == types.GuardThirdPersonHumanAction {
				t.Fatalf("expected human review for %q, got state %s and judgment %+v", draft.draft, got.State, got.Judged)
			}
			continue
		}
		closed := assertClosed(t, f, item.ID, draft.want)
		if closed.Text != draft.draft || got.Judged.Decision != draft.draft ||
			(got.Judged.Guard == types.GuardThirdPersonHumanAction) != (draft.want == types.ClosedBounced) {
			t.Fatalf("judgment = %+v, closure = %+v", got.Judged, closed)
		}
	}

	// A draft saved before an upgrade must pass through the same guard.
	saved := intake(t, f, packet("saved draft"))
	if err := f.db.SaveJudgment(t.Context(), saved.ID, types.Judged{
		Outcome: types.OutcomeAutoAnswer, Classes: []string{"human_action"}, Decision: "David should sign.",
	}); err != nil {
		t.Fatal(err)
	}
	tick(t, f)
	assertClosed(t, f, saved.ID, types.ClosedBounced)
	if evals != len(drafts) || len(f.router.delivered) != 2 {
		t.Fatalf("judge calls = %d, deliveries = %+v", evals, f.router.delivered)
	}

	for days, want := range map[int][2]int{0: {4, 4}, 1: {0, 4}, 7: {0, 0}} {
		report, err := f.db.Report(t.Context(), testTime.AddDate(0, 0, days))
		got := [2]int{report.ThirdPersonHumanActionGuarded, report.ThirdPersonHumanActionGuarded7d}
		if err != nil || got != want {
			t.Fatalf("day +%d: guard counts = %v, want %v, error = %v", days, got, want, err)
		}
	}
}

func TestThirdPersonHumanActionUsesBounceThreshold(t *testing.T) {
	f := setup(t, t.TempDir(), cfg(), func(context.Context, engine.EvaluationRequest) (types.Judged, error) {
		return types.Judged{
			Outcome: types.OutcomeAutoAnswer, Classes: []string{"human_action"}, Decision: "David should sign.",
		}, nil
	})
	env := packet("initial")
	env.Subject = &types.Subject{Key: "confirmation"}
	env.Asker = &types.Asker{Kind: "agent", ID: "asker"}
	for _, key := range []string{"first-draft", "second-draft"} {
		env.IdempotencyKey = key
		item := intake(t, f, env)
		tick(t, f)
		assertClosed(t, f, item.ID, types.ClosedBounced)
	}
	env.IdempotencyKey = "third-draft"
	third := intake(t, f, env)
	tick(t, f)
	if got := escalation(t, f, third.ID); got.State != types.StateDelivered ||
		got.Judged == nil || got.Judged.Guard != types.GuardThirdPersonHumanAction {
		t.Fatalf("third request did not route through the bounce-loop threshold: %+v", got)
	}
	if len(f.router.delivered) != 1 || f.router.delivered[0].channel != "alert" {
		t.Fatalf("deliveries = %+v, want one to the existing alert chain", f.router.delivered)
	}
}
