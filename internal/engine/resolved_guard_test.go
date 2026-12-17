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
