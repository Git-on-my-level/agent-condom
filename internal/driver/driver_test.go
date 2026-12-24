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

func TestANXDeliverPollFindWithdraw(t *testing.T) {
	var asks int
	var withdrawn string
	run := func(_ context.Context, argv []string, _ io.Reader) ([]byte, error) {
		if !slices.Equal(argv[:6], []string{"anx", "--json", "--workspace", "sample", "--as", "router"}) {
			t.Fatalf("command did not use configured scope: %v", argv)
		}
		args := argv[6:]
		switch {
		case args[0] == "ask" && args[1] != "withdraw":
			asks++
			for _, flag := range []string{"--recommend", "Proceed", "--impact", "Affects one workflow.", "--alt", "Hold", "--again", "--review-link", "Subject=https://example.com/review"} {
				if !slices.Contains(args, flag) {
					t.Errorf("%q missing from %v", flag, args)
				}
			}
			if slices.Contains(args, "--why-different") {
				t.Errorf("unsupported --why-different flag present in %v", args)
			}
			if i := slices.Index(args, "--details"); i < 0 || args[i+1] != "Additional evidence.\n\nacdm delivery_id: delivery-item" {
				t.Errorf("expected only evidence and delivery marker: %v", args)
			}
			if args[len(args)-1] != "Same title" {
				t.Errorf("title misplaced: %v", args)
			}
			return []byte(`{"ok":true,"result":{"ask_id":"event:ask-b"}}`), nil
		case args[0] == "ask" && args[1] == "withdraw":
			withdrawn = args[2]
			if !slices.Equal(args[3:], []string{"--reason", "Superseded"}) {
				t.Errorf("withdraw reason missing: %v", args)
			}
			return []byte(`{"ok":true}`), nil
		case slices.Equal(args, []string{"inbox", "list", "--status", "all"}):
			return []byte(`{"ok":true,"result":{"items":[
				{"ask_id":"event:ask-a","title":"Same title","status":"answered","answer":{"outcome":"Hold","text":"Wait","responder":"reviewer"}},
				{"ask_id":"event:ask-b","title":"Same title","status":"open"}
			]}}`), nil
		case slices.Equal(args, []string{"inbox", "list", "--status", "open"}):
			return []byte(`{"ok":true,"result":{"items":[{"ask_id":"event:ask-b","status":"open"}]}}`), nil
		case slices.Equal(args, []string{"inbox", "get", "event:ask-b"}):
			return []byte(`{"ok":true,"result":{"ask_id":"event:ask-b","event":{"payload":{"details":"acdm delivery_id: delivery-item"}}}}`), nil
		default:
			t.Fatalf("unexpected command %v", argv)
			return nil, nil
		}
	}
	d, err := NewDriver(config.ChannelConfig{Driver: "anx", Options: map[string]any{
		"workspace": "sample", "identity": "router", "packet_template": "{{.ResolveCommand}} Agent instructions",
	}}, Dependencies{Runner: run})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	delivered, err := d.Deliver(ctx, types.DeliverRequest{
		DeliveryID: "delivery-item", ExistingHandle: "event:ask-a",
		Envelope: types.Envelope{Question: "Same title", Recommendation: "Proceed",
			Subject:  &types.Subject{URL: "https://example.com/review"},
			Evidence: map[string]any{"impact": "Affects one workflow.", "alternatives": []string{"Hold"}, "details": " Additional evidence. "},
		},
	})
	if err != nil || delivered.Handle != "event:ask-b" || asks != 1 {
		t.Fatalf("Deliver = %+v, %v, asks = %d", delivered, err, asks)
	}
	poll, err := d.Poll(ctx, types.PollRequest{Handles: []string{"event:ask-a", delivered.Handle, "missing"}})
	if err != nil || poll.Results["event:ask-a"].Choice != "Hold" ||
		poll.Results[delivered.Handle].State != types.PollOpen || len(poll.Results) != 2 {
		t.Fatalf("Poll = %+v, %v", poll, err)
	}
	found, err := d.Find(ctx, types.FindRequest{DeliveryID: "delivery-item"})
	if err != nil || found.Handle == nil || *found.Handle != delivered.Handle {
		t.Fatalf("Find = %+v, %v", found, err)
	}
	count, err := d.OpenCount(ctx, types.OpenCountRequest{})
	if err != nil || count.Open != 1 {
		t.Fatalf("OpenCount = %+v, %v", count, err)
	}
	if err := d.Withdraw(ctx, types.WithdrawRequest{Handle: delivered.Handle, Reason: "Superseded"}); err != nil || withdrawn != delivered.Handle {
		t.Fatalf("Withdraw = %v, handle %q", err, withdrawn)
	}
}

func TestANXByUsesHumanWindowNotAgentDeadline(t *testing.T) {
	var by []string
	d := NewANXDriver(func(_ context.Context, argv []string, _ io.Reader) ([]byte, error) {
		if i := slices.Index(argv, "--by"); i >= 0 {
			by = append(by, argv[i+1])
		} else {
			by = append(by, "")
		}
		return []byte(`{"ok":true,"result":{"ask_id":"event:ask"}}`), nil
	}, time.Second)
	deadline := time.Date(2026, 1, 1, 12, 10, 0, 0, time.UTC)
	human := deadline.Add(24 * time.Hour)
	env := types.Envelope{Question: "Rotate the API key in the billing console?", Deadline: &deadline}
	for _, req := range []types.DeliverRequest{
		{DeliveryID: "clamped", Envelope: env, HumanBy: &human},
		{DeliveryID: "legacy", Envelope: env},
	} {
		if _, err := d.Deliver(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{human.Format(time.RFC3339), deadline.Format(time.RFC3339)}; !slices.Equal(by, want) {
		t.Fatalf("--by = %q, want %q", by, want)
	}
}

func TestANXInvalidFlagsIsPermanentAndSurfacesError(t *testing.T) {
	run := func(_ context.Context, _ []string, _ io.Reader) ([]byte, error) {
		return []byte(`{"ok":false,"error":{"code":"invalid_flags","message":"flag provided but not defined: -why-different","retryable":true}}`), nil
	}
	d, err := NewDriver(config.ChannelConfig{Driver: "anx", Options: map[string]any{
		"workspace": "sample", "identity": "gatekeeper",
	}}, Dependencies{Runner: run})
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.Deliver(context.Background(), types.DeliverRequest{
		DeliveryID: "delivery-item",
		Envelope:   types.Envelope{Question: "Test question"},
	})
	if !errors.Is(err, types.ErrPermanent) {
		t.Fatalf("expected ErrPermanent for invalid_flags, got %v", err)
	}
	if !strings.Contains(err.Error(), "invalid_flags") || !strings.Contains(err.Error(), "flag provided but not defined") {
		t.Fatalf("expected error code and message surfaced, got %v", err)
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

func TestANXHumanAskOmitsAgentPacketAndRepeatedRecommendation(t *testing.T) {
	paragraph := strings.Repeat("Review this change. ", 45)
	paragraph = strings.TrimSpace(paragraph) + "?"
	const token = "test-answer-token"
	req := types.DeliverRequest{
		DeliveryID: "delivery-item", AnswerToken: token,
		Envelope: types.Envelope{Question: paragraph, Recommendation: paragraph},
		RenderedPacket: paragraph + "\nRecommendation: " + paragraph +
			"\nUse the interactive question tool.\nacdm resolve item --token " + token +
			"\nt3_thread_organize(action=\"settle\")\nacdm delivery_id: delivery-item",
	}
	var details, button string
	run := func(_ context.Context, args []string, _ io.Reader) ([]byte, error) {
		if slices.Equal(args[2:], []string{"inbox", "list", "--status", "open"}) {
			return []byte(fmt.Sprintf(`{"ok":true,"result":{"items":[{"ask_id":"ask-1","details":%q}]}}`, details)), nil
		}
		get := func(flag string) string { return args[slices.Index(args, flag)+1] }
		details, button = get("--details"), get("--recommend")
		if details != "acdm delivery_id: delivery-item" {
			t.Error("expected only the recovery marker in details")
		}
		command := strings.Join(args, "\n")
		if get("--situation") != paragraph || strings.Count(command, paragraph) != 1 {
			t.Error("expected the full paragraph only in the situation")
		}
		for _, forbidden := range []string{"acdm resolve", "--token", token, "t3_thread_organize", "interactive question tool"} {
			if strings.Contains(command, forbidden) {
				t.Errorf("agent-only content in ask: %q", forbidden)
			}
		}
		if !strings.Contains(get("--impact"), "Review this change") || !strings.Contains(get("--why"), "Review this change") {
			t.Error("expected honest fallbacks for required fields")
		}
		return []byte(`{"ok":true,"result":{"ask_id":"ask-1"}}`), nil
	}
	d := NewANXDriver(run, time.Second)
	ctx := context.Background()
	sent, err := d.Deliver(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	found, err := d.Find(ctx, types.FindRequest{DeliveryID: req.DeliveryID})
	if err != nil || found.Handle == nil || *found.Handle != sent.Handle {
		t.Fatalf("Find = %+v, %v", found, err)
	}
	if got := ExpandANXChoice(types.Escalation{Envelope: req.Envelope}, button); got != paragraph {
		t.Error("the saved envelope did not restore the full recommendation")
	}
}

func TestANXLongRecommendationLabels(t *testing.T) {
	const legacy = "Recommendation (see full text in details)"
	const action = "Approve the change"
	const prefix = "Recommendation:\n  Approve\t the change "
	long := prefix + strings.Repeat("after review ", 70)
	long = long[:867]
	for _, tc := range []struct{ name, judged, want string }{
		{"judged", "  Approve\n  today  ", action + strings.Repeat(" after review", 13) + " after…"},
		{"no judge", "", action + strings.Repeat(" after review", 13) + " after…"},
		{"long judgment", strings.Repeat("Later ", 50), action + strings.Repeat(" after review", 13) + " after…"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := types.DeliverRequest{
				Envelope: types.Envelope{Question: long, Recommendation: long},
				Judged:   types.Judged{Recommendation: tc.judged},
			}
			var button string
			run := func(_ context.Context, args []string, _ io.Reader) ([]byte, error) {
				button = args[slices.Index(args, "--recommend")+1]
				return []byte(`{"ok":true,"result":{"ask_id":"ask-1"}}`), nil
			}
			if _, err := NewANXDriver(run, time.Second).Deliver(context.Background(), req); err != nil {
				t.Fatal(err)
			}
			if button != tc.want {
				t.Fatalf("button = %q, want %q", button, tc.want)
			}
			item := types.Escalation{Envelope: req.Envelope}
			if tc.judged != "" {
				item.Judged = &req.Judged
			}
			for _, answer := range []string{button, legacy} {
				if got := ExpandANXChoice(item, answer); got != long {
					t.Errorf("answer %q did not restore the full terms", answer)
				}
			}
		})
	}
}

func TestANXChoiceLabelsReserveLiteralAnswers(t *testing.T) {
	const sentence = "Ship v1.2 today."
	long := sentence + strings.Repeat(" More context.", 20)
	alt := long + " Wait for confirmation."
	item := types.Escalation{
		Envelope: types.Envelope{Recommendation: long, Default: alt,
			Evidence: map[string]any{"alternatives": []string{"Wait"}}},
		Judged: &types.Judged{Recommendation: "Wait"},
	}
	choices := anxChoices(item.Envelope, item.Judged.Recommendation)
	if len(choices) != 3 {
		t.Fatalf("got %d choices, want 3", len(choices))
	}
	for i, want := range []string{sentence, "Wait", sentence + " (2)"} {
		if choices[i].label != want || ExpandANXChoice(item, want) != choices[i].text {
			t.Errorf("choice %d did not round-trip under %q", i, want)
		}
	}
}

func TestANXChoiceLabelsReserveGeneratedFallback(t *testing.T) {
	long := "Ship v1.2 today." + strings.Repeat(" More context.", 20)
	item := types.Escalation{
		Envelope: types.Envelope{Recommendation: long},
		Judged:   &types.Judged{Recommendation: "Hold / don't proceed"},
	}
	choices := anxChoices(item.Envelope, item.Judged.Recommendation)
	if len(choices) != 2 || choices[0].label == choices[1].label {
		t.Fatalf("labels collide: %+v", choices)
	}
	if got := ExpandANXChoice(item, "Hold / don't proceed"); got != "Hold / don't proceed" {
		t.Errorf("deferral expanded to %q", got)
	}
}

func TestANXDetailsCompareNormalizedText(t *testing.T) {
	long := strings.Repeat("Review\n  carefully. ", 15)
	flat := strings.TrimSpace(strings.ReplaceAll(long, "\n  ", " "))
	choices := anxChoices(types.Envelope{Recommendation: long}, "")
	const marker = "acdm delivery_id: delivery-item"
	for _, tc := range []struct{ situation, extra, notice, want string }{
		{"Context: " + flat, " Context:\t" + long, "", marker},
		{"Decision", " Evidence:\n" + flat, "", "Evidence:\n" + flat + "\n\n" + marker},
		{flat, marker + "\nNotes\n" + marker, "", "Notes\n\n" + marker},
		{flat, "Extra note.", "Alert: bounce_loop\nCallback: cb-1", "Alert: bounce_loop\nCallback: cb-1\n\nExtra note.\n\n" + marker},
	} {
		if got := anxDetails(tc.situation, tc.extra, tc.notice, choices, "delivery-item"); got != tc.want {
			t.Errorf("details = %q, want %q", got, tc.want)
		}
	}
}

func TestANXAlertPreservesNoticeWithoutAgentPacket(t *testing.T) {
	const notice = "Alert: bounce_loop\nError: callback rejected\nCallback: cb-42"
	var gotDetails string
	run := func(_ context.Context, args []string, _ io.Reader) ([]byte, error) {
		gotDetails = args[slices.Index(args, "--details")+1]
		return []byte(`{"ok":true,"result":{"ask_id":"ask-alert"}}`), nil
	}
	_, err := NewANXDriver(run, time.Second).Deliver(context.Background(), types.DeliverRequest{
		DeliveryID:     "alert-1",
		Notification:   true,
		Notice:         notice,
		RenderedPacket: "Use the interactive question tool.\nacdm resolve item --token secret-tok\n\n" + notice,
		Envelope:       types.Envelope{Question: "Original ask", Recommendation: "Check logs"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotDetails, notice) {
		t.Fatalf("alert notice missing from ANX details: %q", gotDetails)
	}
	if !hasMarker(gotDetails, "alert-1") {
		t.Fatalf("delivery marker missing from ANX details: %q", gotDetails)
	}
	for _, forbidden := range []string{"interactive question tool", "acdm resolve", "secret-tok"} {
		if strings.Contains(gotDetails, forbidden) {
			t.Fatalf("agent-only content leaked into ANX alert details: %q", forbidden)
		}
	}
}

func TestANXAnswerButtonsKeepFullTerms(t *testing.T) {
	limit := strings.Repeat("例", 240)
	long := limit + "!"
	alt := limit + "?"
	run := func(_ context.Context, args []string, _ io.Reader) ([]byte, error) {
		get := func(flag string) string { return args[slices.Index(args, flag)+1] }
		details := get("--details")
		if !hasMarker(details, "delivery-item") || !strings.Contains(details, long) || !strings.Contains(details, alt) {
			t.Fatalf("missing terms or marker: %q", details)
		}
		preview := strings.Repeat("例", 199) + "…"
		if get("--recommend") != preview || get("--alt") != limit || !slices.Contains(args, preview+" (2)") {
			t.Fatalf("unexpected buttons: %v", args)
		}
		if get("--if-no-answer") != alt {
			t.Fatal("changed the actual no-answer default")
		}
		return []byte(`{"ok":true,"result":{"ask_id":"ask-1"}}`), nil
	}
	_, err := NewANXDriver(run, time.Second).Deliver(context.Background(), types.DeliverRequest{
		DeliveryID: "delivery-item", RenderedPacket: "Check this request",
		Envelope: types.Envelope{Question: "Decision", Recommendation: long, Default: alt,
			Evidence: map[string]any{"alternatives": []string{limit, long}}},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestANXRejectsOnlyKnownInvalidUnsentInput(t *testing.T) {
	for _, tc := range []struct {
		code, sent string
		want       error
	}{
		{"invalid_request", "false", types.ErrRejected},
		{"invalid_request", "true", types.ErrUncertain},
		{"invalid_request", "null", types.ErrTransient},
		{"busy", "false", types.ErrTransient},
	} {
		run := func(_ context.Context, _ []string, _ io.Reader) ([]byte, error) {
			return []byte(fmt.Sprintf(`{"ok":false,"error":{"code":%q,"message":"invalid proposal","retryable":true,"write_sent":%s}}`, tc.code, tc.sent)), nil
		}
		_, err := NewANXDriver(run, time.Second).Deliver(context.Background(), types.DeliverRequest{Envelope: types.Envelope{Question: "Decision"}})
		if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), "invalid proposal") {
			t.Fatalf("%+v: %v", tc, err)
		}
	}
}

func TestANXAnswerRestoresTermsFromStoredEscalation(t *testing.T) {
	rec, alt := strings.Repeat("yes ", 90), strings.Repeat("hold ", 90)
	literal := "Recommendation (see full text in details)"
	item := types.Escalation{Envelope: types.Envelope{Evidence: map[string]any{"alternatives": []string{literal, alt}}}, Judged: &types.Judged{Recommendation: rec}}
	for button, want := range map[string]string{literal: literal, literal + "*": rec, "Alternative 2 (see full text in details)": alt, "Other": "Other"} {
		if got := ExpandANXChoice(item, button); got != want {
			t.Fatalf("button %q produced %q", button, got)
		}
	}
}
