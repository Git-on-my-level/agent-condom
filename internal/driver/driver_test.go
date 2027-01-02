package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func TestExecDriverVerbsAndExitCodes(t *testing.T) {
	script := scriptFile(t, `case "$1" in
  deliver)
    body=$(cat)
    case "$body" in
      *'"delivery_id":"item-1"'*)
        printf '%s\n' '{"status":"delivered","handle":"handle-1","url":"https://example.com/decision"}' ;;
      *'"delivery_id":"retry"'*) exit 10 ;;
      *'"delivery_id":"reject"'*) exit 11 ;;
      *) printf '%s\n' 'malformed' ;;
    esac ;;
  find) printf '%s\n' '{"handle":null}' ;;
  withdraw) printf '%s\n' '{"ok":true}' ;;
  open_count) printf '%s\n' '{"open":2}' ;;
  poll) printf '%s\n' '{"results":{"handle-1":{"state":"answered","choice":"Proceed"}}}' ;;
  *) exit 11 ;;
esac`)
	d, err := NewExecDriver([]string{script}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	out, err := d.Deliver(ctx, types.DeliverRequest{DeliveryID: "item-1"})
	if err != nil || out.Status != types.DeliveryDelivered || out.Handle != "handle-1" || out.URL == "" {
		t.Fatalf("Deliver = %+v, %v", out, err)
	}
	for id, want := range map[string]error{"retry": types.ErrTransient, "reject": types.ErrPermanent, "bad": types.ErrUncertain} {
		_, err = d.Deliver(ctx, types.DeliverRequest{DeliveryID: id})
		if !errors.Is(err, want) {
			t.Errorf("%s: got %v, want %v", id, err, want)
		}
	}
	if found, err := d.Find(ctx, types.FindRequest{DeliveryID: "missing"}); err != nil || found.Handle != nil {
		t.Fatalf("Find = %+v, %v", found, err)
	}
	if count, err := d.OpenCount(ctx, types.OpenCountRequest{}); err != nil || count.Open != 2 {
		t.Fatalf("OpenCount = %+v, %v", count, err)
	}
	if err := d.Withdraw(ctx, types.WithdrawRequest{Handle: out.Handle}); err != nil {
		t.Fatal(err)
	}
	if poll, err := d.Poll(ctx, types.PollRequest{Handles: []string{out.Handle}}); err != nil || poll.Results[out.Handle].Choice != "Proceed" {
		t.Fatalf("Poll = %+v, %v", poll, err)
	}
}

func TestExecDriverTimeoutKillsProcessGroup(t *testing.T) {
	script := scriptFile(t, `(sleep 0.6 && touch "$1") &
wait`)
	marker := filepath.Join(t.TempDir(), "child-survived")
	d, err := NewExecDriver([]string{script, marker}, 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.Deliver(context.Background(), types.DeliverRequest{})
	if !errors.Is(err, types.ErrUncertain) {
		t.Fatalf("timeout error = %v", err)
	}
	time.Sleep(650 * time.Millisecond)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("background child survived timeout: %v", err)
	}
}

func scriptFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "surface.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestT3ResolutionOrderAndTemplates(t *testing.T) {
	const pr = "https://example.com/project/pull/7"
	for _, tc := range []struct {
		name, preferred, url, key, want string
	}{
		{"preferred link on this node", "local-link", pr, "work-7", "preferred"},
		{"PR ahead of title match", "other-node", pr, "work-7", "pr-thread"},
		{"key ahead of new thread", "", "", "work-7", "key-thread"},
		{"new thread for unknown subject", "", "", "work-8", "new-thread"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sentArgs []string
			var packet string
			run := func(_ context.Context, argv []string, stdin io.Reader) ([]byte, error) {
				switch argv[2] {
				case "list":
					return []byte(`[
					  {"threadId":"key-thread","title":"[DECIDE] Existing (work-7)"},
					  {"threadId":"closed-thread","title":"[DECIDE] Settled (work-8)","settled":true},
					  {"threadId":"archived-thread","title":"[DECIDE] Archived","archived":true},
					  {"threadId":"pr-thread","linkedPullRequest":{"url":"` + pr + `"}},
					  {"threadId":"preferred","link":"local-link"}
					]`), nil
				case "show":
					return []byte(`{"messages":[]}`), nil
				case "send", "start":
					sentArgs = slices.Clone(argv)
					body, err := io.ReadAll(stdin)
					if err != nil {
						t.Fatal(err)
					}
					packet = string(body)
					if argv[2] == "start" {
						return []byte(`{"threadId":"new-thread","link":"created-link"}`), nil
					}
					return []byte(`{"threadId":"` + argv[len(argv)-2] + `"}`), nil
				default:
					t.Fatalf("unexpected command %v", argv)
					return nil, nil
				}
			}
			d, err := NewDriver(config.ChannelConfig{Driver: "t3", Options: map[string]any{
				"project": "sample-project", "provider": "default-provider", "model": "default-model",
				"kind": map[string]any{"review": map[string]any{"provider": "review-provider", "model": "review-model"}},
			}}, Dependencies{Runner: run})
			if err != nil {
				t.Fatal(err)
			}
			req := types.DeliverRequest{
				DeliveryID: "delivery-1", EscalationID: "item-1", AnswerToken: "test-token",
				Judged: types.Judged{Topic: "A change"},
				Envelope: types.Envelope{
					Kind: "review", Question: "Evaluate this change", PreferredHandle: tc.preferred,
					ApprovalRequirement: "Operator must review this sample separately.",
					Subject:             &types.Subject{Key: tc.key, URL: tc.url},
				},
				Options: map[string]any{"packet_template": "Review {{.Topic}} for {{.Key}}."},
			}
			ctx := context.Background()
			out, err := d.Deliver(ctx, req)
			if err != nil || out.Handle != tc.want || out.Status != types.DeliveryDelivered {
				t.Fatalf("Deliver = %+v, %v", out, err)
			}
			if !strings.Contains(packet, "Review A change for "+tc.key) ||
				!strings.Contains(packet, "Fresh human decision required: Operator must review this sample separately.") ||
				!strings.Contains(packet, "acdm resolve item-1 --token test-token") ||
				!hasMarker(packet, "delivery-1") {
				t.Fatalf("invalid packet: %q", packet)
			}
			if tc.want == "new-thread" {
				for _, arg := range []string{"start", "--title=[DECIDE] A change (work-8)", "--provider=review-provider", "--model=review-model", "sample-project"} {
					if !slices.Contains(sentArgs, arg) {
						t.Errorf("expected %q in %v", arg, sentArgs)
					}
				}
			}
			if count, err := d.OpenCount(ctx, types.OpenCountRequest{}); err != nil || count.Open != 1 {
				t.Fatalf("OpenCount = %+v, %v", count, err)
			}
		})
	}
}

func TestT3RollingSendCap(t *testing.T) {
	clock := types.NewFakeClock(time.Unix(3600, 0))
	sends := 0
	run := func(_ context.Context, argv []string, _ io.Reader) ([]byte, error) {
		if argv[2] == "list" {
			return []byte(`[{"threadId":"thread-1","title":"[DECIDE] Example"}]`), nil
		}
		if argv[2] == "show" {
			return []byte(`{"messages":[]}`), nil
		}
		sends++
		return []byte(`{"threadId":"thread-1"}`), nil
	}
	d := NewT3Driver(run, clock, time.Second)
	for i := 0; i < 22; i++ {
		want := types.DeliveryDelivered
		switch i {
		case 20:
			clock.Advance(24*time.Hour - time.Second)
			want = types.DeliveryDeferred
		case 21:
			clock.Advance(time.Second)
		}
		out, err := d.Deliver(context.Background(), types.DeliverRequest{
			DeliveryID: fmt.Sprintf("delivery-%d", i), Envelope: types.Envelope{PreferredHandle: "thread-1"},
		})
		if err != nil || out.Status != want {
			t.Fatalf("send %d: %+v, %v, want %s", i, out, err, want)
		}
	}
	if sends != 21 {
		t.Fatalf("actual sends = %d, want 21", sends)
	}
}

func TestT3FindRequiresExactDeliveryMarker(t *testing.T) {
	run := func(_ context.Context, argv []string, _ io.Reader) ([]byte, error) {
		switch argv[2] {
		case "list":
			return []byte(`[{"threadId":"thread-1","title":"[DECIDE] Example (subject)"}]`), nil
		case "show":
			return []byte(`{"messages":[{"role":"user","text":"Packet\n\nacdm delivery_id: delivery-11"},{"role":"assistant","text":"acdm delivery_id: delivery-1"}]}`), nil
		default:
			t.Fatalf("unexpected command %v", argv)
			return nil, nil
		}
	}
	d := NewT3Driver(run, nil, time.Second)
	for _, id := range []string{"delivery-1", "delivery-11"} {
		found, err := d.Find(context.Background(), types.FindRequest{DeliveryID: id, Options: map[string]any{"subject_key": "subject"}})
		if err != nil || (id == "delivery-1" && found.Handle != nil) ||
			(id == "delivery-11" && (found.Handle == nil || *found.Handle != "thread-1")) {
			t.Fatalf("Find %q = %+v, %v", id, found, err)
		}
	}
}

func TestT3FullWindowRequiresMarker(t *testing.T) {
	for _, marker := range []bool{false, true} {
		t.Run(fmt.Sprintf("marker=%t", marker), func(t *testing.T) {
			messages := make([]map[string]string, 100)
			for i := range messages {
				messages[i] = map[string]string{"role": "user", "text": "other"}
			}
			if marker {
				messages[99]["text"] = "acdm delivery_id: delivery-1"
			}
			sends, shows := 0, 0
			d := NewT3Driver(func(_ context.Context, argv []string, _ io.Reader) ([]byte, error) {
				switch argv[2] {
				case "list":
					return []byte(`[{"threadId":"thread-1","title":"Example (subject)"}]`), nil
				case "send":
					sends++
					return []byte(`{"threadId":"thread-1"}`), nil
				case "show":
					shows++
					return json.Marshal(map[string]any{"messages": messages})
				default:
					t.Fatalf("unexpected write %v", argv)
					return nil, nil
				}
			}, nil, time.Second)
			found, err := d.Find(t.Context(), types.FindRequest{DeliveryID: "delivery-1", Options: map[string]any{"subject_key": "subject"}})
			if marker {
				if err != nil || found.Handle == nil || *found.Handle != "thread-1" {
					t.Fatalf("Find = %+v, %v", found, err)
				}
			} else if !errors.Is(err, types.ErrUncertain) || found.Handle != nil {
				t.Fatalf("Find = %+v, %v", found, err)
			}
			req := types.DeliverRequest{
				DeliveryID: "delivery-1", CheckDuplicate: true,
				Envelope: types.Envelope{Subject: &types.Subject{Key: "subject"}},
			}
			out, err := d.Deliver(t.Context(), req)
			if sends != 0 {
				t.Fatal("retry sent a duplicate")
			}
			if marker {
				if err != nil || out.Handle != "thread-1" || out.Status != types.DeliveryDelivered {
					t.Fatalf("Deliver = %+v, %v", out, err)
				}
			} else if !errors.Is(err, types.ErrUncertain) {
				t.Fatalf("Deliver = %+v, %v", out, err)
			}
			before := shows
			for i, tc := range []struct {
				checkDuplicate bool
				notification   bool
			}{
				{checkDuplicate: false, notification: false},
				{checkDuplicate: true, notification: true},
			} {
				req.CheckDuplicate, req.Notification = tc.checkDuplicate, tc.notification
				out, err := d.Deliver(t.Context(), req)
				if err != nil || out.Handle != "thread-1" || out.Status != types.DeliveryDelivered || sends != i+1 || shows != before {
					t.Fatalf("checkDuplicate=%t notification=%t: got %+v, %v, sends=%d additional shows=%d", tc.checkDuplicate, tc.notification, out, err, sends, shows-before)
				}
			}
		})
	}
}

func TestPresetsRenderUIReviewTemplate(t *testing.T) {
	body, err := os.ReadFile("../../contrib/templates/swe-ui-review.md")
	if err != nil {
		t.Fatal(err)
	}
	// Exercise the JSON-decoded evidence representation used by the router.
	var env types.Envelope
	if err := json.Unmarshal([]byte(`{"question":"Review the layout","evidence":{"renders":["https://example.com/screen"]}}`), &env); err != nil {
		t.Fatal(err)
	}
	out, err := RenderPacket(types.DeliverRequest{Envelope: env, Options: map[string]any{"packet_template": string(body)}})
	if err != nil || !strings.Contains(out, "https://example.com/screen") {
		t.Fatalf("render = %q, %v", out, err)
	}
}

func TestT3DriverSendLimitSurvivesRestart(t *testing.T) {
	stateDir := t.TempDir()
	clock := types.NewFakeClock(time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC))
	run := func(_ context.Context, argv []string, _ io.Reader) ([]byte, error) {
		switch argv[2] {
		case "list":
			return []byte(`[{"threadId":"thr-1","title":"[DECIDE] Ship (TASK-1)","link":"t3://thr-1"}]`), nil
		case "show":
			return []byte(`{"messages":[]}`), nil
		case "send":
			return []byte(`{"threadId":"thr-1","link":"t3://thr-1"}`), nil
		default:
			t.Fatalf("unexpected t3 argv %v", argv)
			return nil, nil
		}
	}
	chCfg := config.ChannelConfig{
		Driver:  "t3",
		Options: map[string]any{"project": "demo", "sends_per_handle_24h": 2},
	}
	req := types.DeliverRequest{
		DeliveryID: "d-1",
		Envelope:   types.Envelope{Question: "Proceed?", Subject: &types.Subject{Key: "TASK-1"}},
	}

	// Instance 1 consumes both 24h slots.
	d1, err := NewDriver(chCfg, Dependencies{Runner: run, Clock: clock, StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		res, err := d1.Deliver(context.Background(), req)
		if err != nil || res.Status != types.DeliveryDelivered {
			t.Fatalf("send %d: %+v, %v", i+1, res, err)
		}
	}

	// Simulate daemon restart: brand-new T3Driver instance using the same StateDir must defer.
	d2, err := NewDriver(chCfg, Dependencies{Runner: run, Clock: clock, StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	res, err := d2.Deliver(context.Background(), req)
	if err != nil || res.Status != types.DeliveryDeferred {
		t.Fatalf("expected deferred after restart, got %+v, %v", res, err)
	}

	// After 24h elapse, slots open again.
	clock.Advance(24*time.Hour + time.Second)
	res, err = d2.Deliver(context.Background(), req)
	if err != nil || res.Status != types.DeliveryDelivered {
		t.Fatalf("expected delivered after 24h window, got %+v, %v", res, err)
	}
}

type failingLedger struct {
	err error
}

func (f failingLedger) CountRecent(context.Context, string, time.Time) (int, error) { return 0, nil }
func (f failingLedger) RecordSend(context.Context, string, time.Time) error         { return f.err }

func TestT3DriverLedgerWriteFailureIsVisible(t *testing.T) {
	sendCalled := false
	run := func(_ context.Context, argv []string, _ io.Reader) ([]byte, error) {
		switch argv[2] {
		case "list":
			return []byte(`[{"threadId":"thr-1","title":"[DECIDE] Ship (TASK-1)","link":"t3://thr-1"}]`), nil
		case "show":
			return []byte(`{"messages":[]}`), nil
		case "send":
			sendCalled = true
			return []byte(`{"threadId":"thr-1","link":"t3://thr-1"}`), nil
		default:
			return nil, nil
		}
	}
	chCfg := config.ChannelConfig{Driver: "t3", Options: map[string]any{"project": "demo", "sends_per_handle_24h": 2}}
	d, err := NewDriver(chCfg, Dependencies{Runner: run, SendLedger: failingLedger{err: errors.New("disk full")}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.Deliver(context.Background(), types.DeliverRequest{
		DeliveryID: "d-1",
		Envelope:   types.Envelope{Question: "Proceed?", Subject: &types.Subject{Key: "TASK-1"}},
	})
	if !errors.Is(err, types.ErrTransient) || sendCalled {
		t.Fatalf("expected ErrTransient without calling t3 send, got err=%v sendCalled=%v", err, sendCalled)
	}
}

func TestT3DriverSleepGateSkipsDeliveryWhenAsleepAndFailsOpen(t *testing.T) {
	const gateCmd = "/fake/focus-gate"
	cases := []struct {
		name       string
		gateOut    string
		gateErr    error
		notif      bool
		exist      string
		wantPerm   bool
		wantT3Call bool
	}{
		{
			name:       "asleep falls through permanently without invoking t3",
			gateOut:    `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny"}}`,
			wantPerm:   true,
			wantT3Call: false,
		},
		{
			name:       "awake delivers normally",
			gateOut:    "",
			wantPerm:   false,
			wantT3Call: true,
		},
		{
			name:       "gate error fails open",
			gateErr:    errors.New("ssh unreachable"),
			wantPerm:   false,
			wantT3Call: true,
		},
		{
			name:       "notification bypasses sleep gate",
			gateOut:    `{"hookSpecificOutput":{"permissionDecision":"deny"}}`,
			notif:      true,
			wantPerm:   false,
			wantT3Call: true,
		},
		{
			name:       "existing handle bypasses sleep gate",
			gateOut:    `{"hookSpecificOutput":{"permissionDecision":"deny"}}`,
			exist:      "thr-existing",
			wantPerm:   false,
			wantT3Call: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t3Called := false
			run := func(_ context.Context, argv []string, _ io.Reader) ([]byte, error) {
				if argv[0] == gateCmd {
					return []byte(tc.gateOut), tc.gateErr
				}
				t3Called = true
				switch argv[2] {
				case "list":
					if tc.exist != "" {
						return []byte(`[{"threadId":"thr-existing","title":"[DECIDE] Ship (TASK-1)","link":"t3://thr-existing"}]`), nil
					}
					return []byte(`[]`), nil
				case "show":
					return []byte(`{"messages":[]}`), nil
				case "start", "send":
					return []byte(`{"threadId":"thr-1","link":"t3://thr-1"}`), nil
				default:
					return nil, nil
				}
			}
			chCfg := config.ChannelConfig{
				Driver:  "t3",
				Options: map[string]any{"project": "demo", "sleep_gate_cmd": gateCmd},
			}
			d, err := NewDriver(chCfg, Dependencies{Runner: run})
			if err != nil {
				t.Fatal(err)
			}
			res, err := d.Deliver(context.Background(), types.DeliverRequest{
				DeliveryID:     "d-1",
				Notification:   tc.notif,
				ExistingHandle: tc.exist,
				Envelope:       types.Envelope{Question: "Proceed?", Subject: &types.Subject{Key: "TASK-1"}},
			})
			if tc.wantPerm {
				if !errors.Is(err, types.ErrPermanent) {
					t.Fatalf("expected ErrPermanent, got res=%+v err=%v", res, err)
				}
			} else if err != nil || res.Status != types.DeliveryDelivered {
				t.Fatalf("expected delivered, got res=%+v err=%v", res, err)
			}
			if t3Called != tc.wantT3Call {
				t.Fatalf("t3Called=%v want=%v", t3Called, tc.wantT3Call)
			}
		})
	}
}

func TestT3DriverOpenCountIsolatesByTitlePrefix(t *testing.T) {
	run := func(_ context.Context, argv []string, _ io.Reader) ([]byte, error) {
		return []byte(`[
			{"threadId":"t1","title":"[DECIDE] Gate 1 (SCA-1)"},
			{"threadId":"t2","title":"[DECIDE] Gate 2 (SCA-2)"},
			{"threadId":"t3","title":"[UI] PR #42 (omi#42)"}
		]`), nil
	}
	d, err := NewDriver(config.ChannelConfig{Driver: "t3", Options: map[string]any{"project": "demo"}}, Dependencies{Runner: run})
	if err != nil {
		t.Fatal(err)
	}
	dec, err := d.OpenCount(context.Background(), types.OpenCountRequest{})
	if err != nil || dec.Open != 2 {
		t.Fatalf("default [DECIDE] OpenCount = %+v, %v; want 2", dec, err)
	}
	ui, err := d.OpenCount(context.Background(), types.OpenCountRequest{Options: map[string]any{"title_prefix": "[UI]"}})
	if err != nil || ui.Open != 1 {
		t.Fatalf("[UI] OpenCount = %+v, %v; want 1", ui, err)
	}
}
