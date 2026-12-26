package cli_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/api"
	"github.com/Git-on-my-level/agent-condom/internal/cli"
	"github.com/Git-on-my-level/agent-condom/internal/driver"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

// inboxClient reports the configured escalation states; a non-nil err makes
// every lookup fail as the given error.
type inboxClient struct {
	cli.Client
	states map[string]types.EscalationState
	err    error
}

func (f *inboxClient) Get(_ context.Context, id string, _ time.Duration) (types.Escalation, error) {
	if f.err != nil {
		return types.Escalation{}, f.err
	}
	return types.Escalation{ID: id, State: f.states[id]}, nil
}

// inboxFixture writes node and config files whose inbox channel lives in
// <data>/inbox/inbox, plus an open escalation, a closed escalation and a notice.
func inboxFixture(t *testing.T) (deps cli.Deps, dir string) {
	t.Helper()
	root := t.TempDir()
	data := filepath.Join(root, "data")
	node := writeFile(t, root, "node.toml", fmt.Sprintf("name = \"node\"\ndata_dir = %q\n", data))
	cfg := writeFile(t, root, "config.toml", "[alerts]\nchain = [\"inbox\"]\n\n[channel.inbox]\ndriver = \"inbox\"\nhome = \"*\"\n")
	dir = filepath.Join(data, "inbox", "inbox")
	now := time.Now().UTC()
	items := []driver.InboxItem{
		{Handle: "open-1", Channel: "inbox", DeliveryID: "open-1", EscalationID: "node-open", DeliveredAt: now.Add(-5 * time.Minute).Format(time.RFC3339),
			Kind: driver.InboxKindEscalation, Topic: "Drop table users", Urgency: "blocking", Classes: []string{"destructive"},
			Packet: "Drop table users?\n\nRecommendation: no", ResolveCommand: "acdm resolve node-open --token tok-open"},
		{Handle: "closed-1", Channel: "inbox", DeliveryID: "closed-1", EscalationID: "node-closed", DeliveredAt: now.Add(-10 * time.Minute).Format(time.RFC3339),
			Kind: driver.InboxKindEscalation, Topic: "Old question", Urgency: "async", Packet: "Old?", ResolveCommand: "acdm resolve node-closed --token tok-closed"},
		{Handle: "notice-1", Channel: "inbox", DeliveryID: "notice-1", EscalationID: "node-notice", DeliveredAt: now.Add(-time.Minute).Format(time.RFC3339),
			Kind: driver.InboxKindNotice, Topic: "Alert", Urgency: "async", Packet: "Alert: undeliverable"},
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		body, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, dir, item.Handle+".json", string(body))
	}
	states := map[string]types.EscalationState{"node-open": types.StateDelivered, "node-closed": types.StateClosed}
	return cli.Deps{NodePath: node, ConfigPath: cfg, Client: &inboxClient{states: states}}, dir
}

func TestInboxPrunesClosedAndPrintsJSON(t *testing.T) {
	deps, dir := inboxFixture(t)
	code, out, stderr := run(t, []string{"inbox", "--json"}, "", deps)
	if code != 0 || stderr != "" {
		t.Fatalf("inbox --json = %d, stderr %q", code, stderr)
	}
	var items []driver.InboxItem
	if err := json.Unmarshal([]byte(out), &items); err != nil {
		t.Fatalf("json output %q: %v", out, err)
	}
	if len(items) != 1 || items[0].EscalationID != "node-open" {
		t.Fatalf("items = %+v", items)
	}
	if _, err := os.Stat(filepath.Join(dir, "closed-1.json")); !os.IsNotExist(err) {
		t.Fatalf("closed escalation was not pruned: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "open-1.json")); err != nil {
		t.Fatalf("open escalation was removed: %v", err)
	}
}

func TestInboxHumanOutputWithNotices(t *testing.T) {
	deps, _ := inboxFixture(t)
	code, out, _ := run(t, []string{"inbox", "--all", "--text"}, "", deps)
	if code != 0 {
		t.Fatalf("inbox --all = %d", code)
	}
	for _, want := range []string{
		"## node-open  (", "blocking, classes: destructive)", "Drop table users?",
		"Resolve: acdm resolve node-open --token tok-open\n", "Answer by adding --choice",
		"## node-notice  (",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "node-closed") {
		t.Errorf("closed escalation shown:\n%s", out)
	}
}

func TestInboxHookPrintsCompactBlock(t *testing.T) {
	deps, _ := inboxFixture(t)
	code, out, _ := run(t, []string{"inbox", "--hook"}, "", deps)
	if code != 0 {
		t.Fatalf("inbox --hook = %d", code)
	}
	if strings.Contains(out, "tok-open") || strings.Contains(out, "acdm resolve") {
		t.Fatalf("hook output leaks the answer token: %q", out)
	}
	want := "acdm: 1 open escalation(s) need your human's decision.\n" +
		"- Drop table users (node-open, blocking)\n" +
		"If you are your human's front-door agent, run `acdm inbox` for each packet and its resolve command, present them, and resolve with the human's answer. Otherwise ignore this; never resolve your own asks.\n"
	if out != want {
		t.Fatalf("hook output = %q, want %q", out, want)
	}
}

func TestInboxHookEmptyPrintsNothing(t *testing.T) {
	deps, dir := inboxFixture(t)
	deps.Client = &inboxClient{states: map[string]types.EscalationState{"node-open": types.StateClosed, "node-closed": types.StateClosed}}
	code, out, stderr := run(t, []string{"inbox", "--hook"}, "", deps)
	if code != 0 || out != "" || stderr != "" {
		t.Fatalf("empty hook = %d, %q, %q", code, out, stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, "open-1.json")); !os.IsNotExist(err) {
		t.Fatalf("closed open-1 not pruned: %v", err)
	}
	code, out, _ = run(t, []string{"inbox", "--text"}, "", deps)
	if code != 0 || out != "No open escalations.\n" {
		t.Fatalf("empty human output = %d, %q", code, out)
	}
}

func TestInboxUnreachableListsWithoutPruning(t *testing.T) {
	deps, dir := inboxFixture(t)
	deps.Client = &inboxClient{err: fmt.Errorf("get: %w", api.ErrUnreachable)}
	code, out, stderr := run(t, []string{"inbox", "--json"}, "", deps)
	if code != 0 {
		t.Fatalf("unreachable inbox = %d, stderr %q", code, stderr)
	}
	if !strings.Contains(stderr, "acdm node unreachable; showing items without pruning") {
		t.Fatalf("stderr = %q", stderr)
	}
	var items []driver.InboxItem
	if err := json.Unmarshal([]byte(out), &items); err != nil || len(items) != 2 {
		t.Fatalf("expected both escalations listed, got %q (%v)", out, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "closed-1.json")); err != nil {
		t.Fatalf("item pruned while node unreachable: %v", err)
	}
}

func TestInboxHumanOutputHandlesMalformedDeliveredAt(t *testing.T) {
	deps, dir := inboxFixture(t)
	bad := driver.InboxItem{
		Handle: "bad-time", Channel: "inbox", DeliveryID: "bad-time", EscalationID: "node-open",
		DeliveredAt: "not-a-timestamp", Kind: driver.InboxKindEscalation, Topic: "Check timestamp",
		Urgency: "async", Packet: "Check timestamp?",
	}
	body, err := json.Marshal(bad)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "bad-time.json", string(body))
	code, out, _ := run(t, []string{"inbox", "--text"}, "", deps)
	if code != 0 {
		t.Fatalf("inbox --text = %d", code)
	}
	if !strings.Contains(out, "(unknown ago, async)") {
		t.Fatalf("expected unknown age for malformed delivered_at:\n%s", out)
	}
}

func TestInboxPrunesExpiredNoticesAndPreservesMalformedNoticeTimestamp(t *testing.T) {
	deps, dir := inboxFixture(t)
	old := driver.InboxItem{
		Handle: "notice-old", Channel: "inbox", DeliveryID: "notice-old", EscalationID: "node-old-notice",
		DeliveredAt: time.Now().UTC().Add(-8 * 24 * time.Hour).Format(time.RFC3339),
		Kind:        driver.InboxKindNotice, Topic: "Old alert", Urgency: "async", Packet: "Alert: expired",
	}
	malformed := driver.InboxItem{
		Handle: "notice-bad-time", Channel: "inbox", DeliveryID: "notice-bad-time", EscalationID: "node-bad-notice",
		DeliveredAt: "not-a-timestamp",
		Kind:        driver.InboxKindNotice, Topic: "Bad time alert", Urgency: "async", Packet: "Alert: malformed",
	}
	for _, item := range []driver.InboxItem{old, malformed} {
		body, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, dir, item.Handle+".json", string(body))
	}

	code, out, stderr := run(t, []string{"inbox", "--all", "--text"}, "", deps)
	if code != 0 || stderr != "" {
		t.Fatalf("inbox --all --text = %d, stderr %q", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, "notice-old.json")); !os.IsNotExist(err) {
		t.Fatalf("expired notice was not pruned: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "notice-bad-time.json")); err != nil {
		t.Fatalf("notice with malformed delivered_at was wrongly pruned: %v", err)
	}
	if !strings.Contains(out, "## node-bad-notice  (unknown ago, async)") {
		t.Fatalf("malformed notice missing from output:\n%s", out)
	}
}
