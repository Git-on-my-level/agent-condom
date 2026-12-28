package engine_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/engine"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func readJSONL[T any](t *testing.T, path string) []T {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var records []T
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		var record T
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			t.Fatal(err)
		}
		records = append(records, record)
	}
	return records
}

func TestMinHumanTTLOutlivesAgentDeadline(t *testing.T) {
	f := setup(t, t.TempDir(), cfg(), judgment(types.OutcomeEscalate))
	deadline := testTime.Add(10 * time.Minute)
	env := packet("short-wait")
	env.Deadline = &deadline
	item := intake(t, f, env)
	expires, err := f.db.ExpiresAt(t.Context(), item.ID)
	if err != nil || expires.Before(testTime.Add(24*time.Hour)) {
		t.Fatalf("expires_at = %s, want at least 24h after intake: %v", expires, err)
	}
	f.clock.Advance(11 * time.Minute)
	tick(t, f)
	if got := escalation(t, f, item.ID); got.State != types.StateDelivered {
		t.Fatalf("an elapsed agent deadline closed the human ask: %+v", got)
	}

	options := cfg()
	options.Projects["default"] = config.ProjectConfig{Mode: config.ModeLive, MinHumanTTL: "0s", Routes: options.Projects["default"].Routes}
	g := setup(t, t.TempDir(), options, judgment(types.OutcomeEscalate))
	item = intake(t, g, env)
	if expires, err := g.db.ExpiresAt(t.Context(), item.ID); err != nil || !expires.Equal(deadline.Add(24*time.Hour)) {
		t.Fatalf("0s TTL keeps the legacy deadline+24h expiry, got %s, %v", expires, err)
	}
}

func TestTransientOutageRetriesAcrossHumanTTL(t *testing.T) {
	f := setup(t, t.TempDir(), cfg(), judgment(types.OutcomeEscalate))
	f.router.deliverErr["operator"] = types.ErrTransient
	item := intake(t, f, packet("flaky"))
	// Spend the per-delivery backoff and several requeue rounds: 20h of outage.
	for range 200 {
		tick(t, f)
		f.clock.Advance(6 * time.Minute)
	}
	got := escalation(t, f, item.ID)
	if got.State == types.StateClosed {
		t.Fatalf("transient outage closed the ask early: %+v", got.Closed)
	}
	requeueAlerts := 0
	for _, alert := range f.router.alerts {
		if alert.Condition == "undeliverable_requeued" {
			requeueAlerts++
		}
	}
	if requeueAlerts != 1 {
		t.Fatalf("want one requeue alert, got %d", requeueAlerts)
	}
	delete(f.router.deliverErr, "operator")
	f.clock.Advance(time.Hour)
	tick(t, f)
	if got := escalation(t, f, item.ID); got.State != types.StateDelivered {
		t.Fatalf("recovered channel did not deliver: %+v", got)
	}

	// A permanent failure still closes the escalation.
	f.router.deliverErr["operator"] = types.ErrPermanent
	broken := intake(t, f, packet("broken"))
	tick(t, f)
	assertClosed(t, f, broken.ID, types.ClosedUndeliverable)
}

func TestShadowAuditSamplesAutoAnswersDeterministically(t *testing.T) {
	dir := t.TempDir()
	options := cfg()
	options.Judge.ShadowAuditRate = 0.5
	f := setup(t, dir, options, judgment(types.OutcomeAutoAnswer))
	const n = 200
	for i := range n {
		intake(t, f, packet(fmt.Sprintf("audit-%d", i)))
	}
	tick(t, f)
	path := filepath.Join(dir, engine.ShadowAuditFile)
	records := readJSONL[engine.ShadowAuditRecord](t, path)
	if len(records) < n/4 || len(records) > 3*n/4 {
		t.Fatalf("sampled %d of %d at rate 0.5", len(records), n)
	}
	for _, record := range records {
		if record.Type != "shadow_audit" || record.Judged.Outcome != types.OutcomeAutoAnswer || record.EscalationID == "" {
			t.Fatalf("record = %+v", record)
		}
		if !engine.ShadowSampled(record.EscalationID, 0.5) {
			t.Fatalf("recorded an unsampled id %s", record.EscalationID)
		}
	}
	if engine.ShadowSampled("any", 0) || !engine.ShadowSampled("any", 1) {
		t.Fatal("rate bounds")
	}
	for i := range 50 {
		id := fmt.Sprintf("id-%d", i)
		if engine.ShadowSampled(id, 0.3) != engine.ShadowSampled(id, 0.3) {
			t.Fatal("sampling is not deterministic")
		}
	}
}

func TestUncertainOutageRetriesAcrossHumanTTL(t *testing.T) {
	f := setup(t, t.TempDir(), cfg(), judgment(types.OutcomeEscalate))
	f.router.deliverErr["operator"] = types.ErrUncertain
	item := intake(t, f, packet("timeouts"))
	for range 200 {
		tick(t, f)
		f.clock.Advance(6 * time.Minute)
	}
	if got := escalation(t, f, item.ID); got.State == types.StateClosed {
		t.Fatalf("uncertain exhaustion closed the ask early: %+v", got.Closed)
	}
	delete(f.router.deliverErr, "operator")
	f.clock.Advance(time.Hour)
	tick(t, f)
	if got := escalation(t, f, item.ID); got.State != types.StateDelivered {
		t.Fatalf("recovered channel did not deliver: %+v", got)
	}
}

func TestFoundDeliveryStartsHumanWindow(t *testing.T) {
	options := cfg()
	options.Channels = map[string]config.ChannelConfig{"operator": {Driver: "anx"}}
	f := setup(t, t.TempDir(), options, judgment(types.OutcomeEscalate))
	f.router.deliverErr["operator"] = types.ErrUncertain
	deadline := testTime.Add(10 * time.Minute)
	env := packet("found-late")
	env.Deadline = &deadline
	item := intake(t, f, env)
	tick(t, f)
	f.router.findHandle = map[string]string{"operator": "found-handle"}
	f.clock.Advance(20 * time.Hour)
	tick(t, f)
	if got := escalation(t, f, item.ID); got.State != types.StateDelivered {
		t.Fatalf("found delivery not recorded: %+v", got)
	}
	expires, err := f.db.ExpiresAt(t.Context(), item.ID)
	if err != nil || expires.Before(f.clock.Now().Add(config.DefaultMinHumanTTL)) {
		t.Fatalf("found delivery expires at %s, want >= now+%s: %v", expires, config.DefaultMinHumanTTL, err)
	}
}

func TestNotifyPrecedentRunsHookAndSkipsContext(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "precedent.json")
	options := cfg()
	proj := options.Projects["default"]
	proj.OnPrecedentCmd = []string{"/bin/sh", "-c", `cat > "$1.tmp" && mv "$1.tmp" "$1"`, "hook", out}
	options.Projects["default"] = proj
	f := setup(t, dir, options, judgment(types.OutcomeAutoAnswer))

	// Context-only auto precedents must not invoke on_precedent_cmd.
	f.engine.NotifyPrecedent(types.Precedent{ID: "ctx-1", Project: "default", RuleText: "context", Status: "context", Active: true})
	time.Sleep(100 * time.Millisecond)
	if _, err := os.Stat(out); err == nil {
		t.Fatal("on_precedent_cmd ran for context-only precedent")
	}

	// Standing precedents invoke on_precedent_cmd asynchronously.
	f.engine.NotifyPrecedent(types.Precedent{
		ID: "r-1", Project: "default", RuleText: "Postgres only", Words: "Postgres only",
		Question: "Which DB?", Status: "in_force", Active: true,
	})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(out)
		if err == nil {
			if !strings.Contains(string(data), `"id":"r-1"`) || !strings.Contains(string(data), `"words":"Postgres only"`) {
				t.Fatalf("unexpected hook payload: %s", data)
			}
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("on_precedent_cmd did not write output before timeout")
}
