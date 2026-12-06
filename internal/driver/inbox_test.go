package driver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

var inboxClock = types.NewFakeClock(time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC))

func newTestInbox(t *testing.T, options map[string]any) (types.Driver, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "inbox")
	if options == nil {
		options = map[string]any{}
	}
	options["dir"] = dir
	options["_channel"] = "inbox"
	d, err := NewDriver(config.ChannelConfig{Driver: "inbox", Home: "*", Options: options}, Dependencies{Clock: inboxClock})
	if err != nil {
		t.Fatal(err)
	}
	return d, dir
}

func escalationRequest(delivery string) types.DeliverRequest {
	return types.DeliverRequest{
		DeliveryID:   delivery,
		EscalationID: "node-esc-1",
		Envelope: types.Envelope{
			Question:       "Deploy to production?",
			Recommendation: "wait for the canary",
			Default:        "hold",
			Subject:        &types.Subject{URL: "https://example.com/pr/1"},
		},
		Judged:      types.Judged{Topic: "Deploy", Urgency: types.UrgencyBlocking, Classes: []string{"destructive"}},
		AnswerToken: "tok-123",
	}
}

func readInboxJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestInboxRoundTrip(t *testing.T) {
	d, dir := newTestInbox(t, nil)
	ctx := context.Background()
	resp, err := d.Deliver(ctx, escalationRequest("del-1"))
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != types.DeliveryDelivered || resp.Handle != "del-1" {
		t.Fatalf("deliver = %+v", resp)
	}
	path := filepath.Join(dir, "del-1.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %v", info.Mode().Perm())
	}
	if dirInfo, err := os.Stat(dir); err != nil || dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode = %v, %v", dirInfo, err)
	}
	item := readInboxJSON(t, path)
	want := map[string]any{
		"handle": "del-1", "channel": "inbox", "delivery_id": "del-1", "escalation_id": "node-esc-1",
		"delivered_at": "2026-12-06T10:00:00Z", "kind": "escalation", "topic": "Deploy",
		"question": "Deploy to production?", "recommendation": "wait for the canary", "default": "hold",
		"urgency": "blocking", "subject_url": "https://example.com/pr/1",
		"resolve_command": "acdm resolve node-esc-1 --token tok-123",
	}
	for key, value := range want {
		if item[key] != value {
			t.Errorf("%s = %v, want %v", key, item[key], value)
		}
	}
	if classes, _ := item["classes"].([]any); len(classes) != 1 || classes[0] != "destructive" {
		t.Errorf("classes = %v", item["classes"])
	}
	if packet, _ := item["packet"].(string); !strings.Contains(packet, "Deploy to production?") || !strings.Contains(packet, "acdm resolve node-esc-1 --token tok-123") {
		t.Errorf("packet = %q", packet)
	}

	found, err := d.Find(ctx, types.FindRequest{DeliveryID: "del-1"})
	if err != nil || found.Handle == nil || *found.Handle != "del-1" {
		t.Fatalf("find = %+v, %v", found, err)
	}
	count, err := d.OpenCount(ctx, types.OpenCountRequest{})
	if err != nil || count.Open != 1 {
		t.Fatalf("open_count = %+v, %v", count, err)
	}
	poll, err := d.Poll(ctx, types.PollRequest{Handles: []string{"del-1"}})
	if err != nil || len(poll.Results) != 0 {
		t.Fatalf("poll = %+v, %v", poll, err)
	}
	if err := d.Withdraw(ctx, types.WithdrawRequest{Handle: "del-1", Reason: "closed"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("item still present after withdraw: %v", err)
	}
	found, err = d.Find(ctx, types.FindRequest{DeliveryID: "del-1"})
	if err != nil || found.Handle != nil {
		t.Fatalf("find after withdraw = %+v, %v", found, err)
	}
	if err := d.Withdraw(ctx, types.WithdrawRequest{Handle: "del-1"}); err != nil {
		t.Fatalf("withdraw of missing item: %v", err)
	}
}

func TestInboxNoticeKind(t *testing.T) {
	d, dir := newTestInbox(t, nil)
	req := types.DeliverRequest{
		DeliveryID: "notice-1", EscalationID: "node-esc-2", Notification: true,
		Envelope: types.Envelope{Question: "undeliverable"},
		Judged:   types.Judged{Topic: "undeliverable", Urgency: types.UrgencyAsync},
		Notice:   "Alert: undeliverable",
	}
	if _, err := d.Deliver(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	item := readInboxJSON(t, filepath.Join(dir, "notice-1.json"))
	if item["kind"] != "notice" || item["resolve_command"] != "" {
		t.Fatalf("notice item = %v", item)
	}
	if packet, _ := item["packet"].(string); !strings.HasPrefix(packet, "Alert: undeliverable") {
		t.Fatalf("notice packet = %q", packet)
	}
	count, err := d.OpenCount(context.Background(), types.OpenCountRequest{})
	if err != nil || count.Open != 0 {
		t.Fatalf("notices must not count as open: %+v, %v", count, err)
	}
}

func TestInboxRedeliveryOverwritesAndDoesNotNotifyAgain(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "notify.log")
	script := scriptFile(t, `cat >> "`+logPath+`"; echo >> "`+logPath+`"`)
	d, dir := newTestInbox(t, map[string]any{"notify": []any{script}})
	ctx := context.Background()
	if _, err := d.Deliver(ctx, escalationRequest("del-2")); err != nil {
		t.Fatal(err)
	}
	updated := escalationRequest("del-2")
	updated.Envelope.Question = "Deploy again?"
	resp, err := d.Deliver(ctx, types.DeliverRequest{
		DeliveryID: "del-2", EscalationID: updated.EscalationID, Envelope: updated.Envelope,
		Judged: updated.Judged, AnswerToken: updated.AnswerToken, ExistingHandle: "del-2",
	})
	if err != nil || resp.Handle != "del-2" {
		t.Fatalf("redeliver = %+v, %v", resp, err)
	}
	item := readInboxJSON(t, filepath.Join(dir, "del-2.json"))
	if item["question"] != "Deploy again?" {
		t.Fatalf("item not overwritten: %v", item["question"])
	}
	body, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(body), "Deploy to production?"); n != 1 || strings.Contains(string(body), "Deploy again?") {
		t.Fatalf("notify ran on re-delivery or with wrong packet: %q", body)
	}
}

func TestInboxNotifyReceivesPacketAndFailureIsBestEffort(t *testing.T) {
	stdin := filepath.Join(t.TempDir(), "stdin.txt")
	d, _ := newTestInbox(t, map[string]any{"notify": []any{scriptFile(t, `cat > "`+stdin+`"`)}})
	if _, err := d.Deliver(context.Background(), escalationRequest("del-3")); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(stdin)
	if err != nil || !strings.Contains(string(body), "Deploy to production?") {
		t.Fatalf("notify stdin = %q, %v", body, err)
	}

	failing, _ := newTestInbox(t, map[string]any{"notify": []any{scriptFile(t, `exit 3`)}})
	if resp, err := failing.Deliver(context.Background(), escalationRequest("del-4")); err != nil || resp.Handle != "del-4" {
		t.Fatalf("failing notify must not fail delivery: %+v, %v", resp, err)
	}
}

func TestInboxRejectsPathLikeIdentifiers(t *testing.T) {
	d, dir := newTestInbox(t, nil)
	_, err := d.Deliver(context.Background(), escalationRequest("../escape"))
	if !errors.Is(err, types.ErrPermanent) {
		t.Fatalf("deliver with path separator = %v", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "escape.json")); !os.IsNotExist(err) {
		t.Fatalf("path escape wrote a file: %v", err)
	}
	if err := d.Withdraw(context.Background(), types.WithdrawRequest{Handle: "a/b"}); !errors.Is(err, types.ErrPermanent) {
		t.Fatalf("withdraw with separator = %v", err)
	}
}

func TestInboxNotifyOptionMustBeStrings(t *testing.T) {
	_, err := NewDriver(config.ChannelConfig{Driver: "inbox", Options: map[string]any{"notify": []any{1}}}, Dependencies{})
	if err == nil {
		t.Fatal("expected error for non-string notify entry")
	}
}
