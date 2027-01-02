package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/driver"
	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func captureDeskCallbacks(t *testing.T, env *types.Envelope) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "out")
	env.Callback = &types.CallbackSpec{Type: "exec", Argv: []string{"sh", "-c", `cat >> "$OUT"`}, Env: map[string]string{"OUT": out}}
	return out
}

func TestDeskFollowUpAndDecisionAcrossRestart(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	var stage atomic.Int32
	ch := feedConfig(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/ws/asks":
			if r.Method == "POST" {
				io.WriteString(w, `{"workspace_id":"ws","ask_id":"a","thread_id":"t"}`)
			} else {
				io.WriteString(w, `{"asks":[{"ask_id":"a","thread_id":"t","version":2,"pending_follow_up":{"body":"Why?","version":2}}]}`)
			}
		case "/v2/ws/events":
			after := r.URL.Query().Get("after")
			if r.URL.Query().Get("wait") != "0s" {
				t.Error(r.URL)
			}
			switch stage.Load() {
			case 0:
				if after != "0" {
					t.Error(after)
				}
				io.WriteString(w, `{"events":[],"next_cursor":0}`)
			case 1:
				if after != "0" {
					t.Error(after)
				}
				io.WriteString(w, `{"events":[{"workspace_id":"ws","ask_id":"a","thread_id":"t","delivery_id":"event1","kind":"reply","seq":42,"version":2,"entry":{"body":"Why?"},"answer":{"response_text":"stale","assurance":3}}],"next_cursor":42}`)
			case 2:
				if after != "42" {
					t.Error(after)
				}
				io.WriteString(w, `{"events":[],"next_cursor":42}`)
			case 3:
				if after != "42" {
					t.Error(after)
				}
				io.WriteString(w, `{"events":[{"workspace_id":"ws","ask_id":"a","thread_id":"t","delivery_id":"event2","kind":"decide","seq":47,"version":4,"answer":{"response_text":"hold","option_id":"b","comment":"Later","item_verdicts":{"a":"approve"},"proposal_revision":1,"assurance":3,"human":"h"}}],"next_cursor":47}`)
			}
		case "/v2/ws/asks/t/reply":
			var body map[string]any
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil || body["body"] != "Because" || body["request_key"] == "" {
				t.Error(body)
			}
			if body["version"] != float64(2) {
				w.WriteHeader(409)
				return
			}
			stage.Store(3)
		default:
			t.Error(r.URL)
		}
	})
	f := deskFixture(t, dir, cfg(), ch)
	env := packet("two-way")
	env.Evidence = map[string]any{"supports_replies": true, "alternatives": []string{"hold", "go"}}
	out := captureDeskCallbacks(t, &env)
	item := intake(t, f, env)
	tick(t, f)
	stage.Store(1)
	tick(t, f)
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	f = deskFixture(t, dir, cfg(), ch)
	stage.Store(2)
	tick(t, f)
	if got := escalation(t, f, item.ID); got.Closed != nil || got.State != types.StateDelivered {
		t.Fatal(got)
	}
	if err := f.engine.Reply(ctx, item.ID, "Because", 1); !errors.Is(err, driver.ErrDeskConflict) {
		t.Fatal(err)
	}
	if err := f.engine.Reply(ctx, item.ID, "Because", 2); err != nil {
		t.Fatal(err)
	}
	tick(t, f)
	closed := assertClosed(t, f, item.ID, types.ClosedResolved)
	if closed.Choice != "hold" || closed.Text != "hold" || closed.Desk.OptionID != "b" || closed.Desk.Comment != "Later" || string(closed.Desk.ItemVerdicts) != `{"a":"approve"}` {
		t.Fatal(closed)
	}
	if err := f.engine.Reply(ctx, item.ID, "Because", 2); err == nil {
		t.Fatal("replied after closure")
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	var first, last types.CallbackPayload
	if len(lines) != 2 || json.Unmarshal([]byte(lines[0]), &first) != nil || json.Unmarshal([]byte(lines[1]), &last) != nil ||
		first.Event != "follow_up" || first.Body != "Why?" || first.DeliveryID != "event1" || first.Version != 2 || first.Escalation.Closed != nil ||
		last.Phase != types.CallbackPhaseClosed || last.Escalation.Closed.Desk.Comment != "Later" {
		t.Fatalf("callbacks: %s", data)
	}
}

func TestDeskCorrectionAfterSiblingRelay(t *testing.T) {
	var relayed atomic.Bool
	ch := feedConfig(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/ws/asks":
			io.WriteString(w, `{"workspace_id":"ws","ask_id":"a","thread_id":"t"}`)
		case "/v2/ws/asks/t/relay":
			relayed.Store(true)
		case "/v2/ws/events":
			if !relayed.Load() {
				io.WriteString(w, `{"events":[],"next_cursor":0}`)
				return
			}
			if r.URL.Query().Get("after") == "6" {
				io.WriteString(w, `{"events":[],"next_cursor":6}`)
				return
			}
			io.WriteString(w, `{"events":[{"workspace_id":"ws","ask_id":"a","thread_id":"t","delivery_id":"fix","kind":"answer.corrected","seq":6,"version":3,"answer":{"response_text":"No","option_id":"stop","comment":"Not yet","proposal_revision":1,"assurance":3,"human":"h"}}],"next_cursor":6}`)
		default:
			t.Error(r.URL)
		}
	})
	ctx := t.Context()
	f := deskFixture(t, t.TempDir(), cfg(), ch)
	env := packet("correct")
	captureDeskCallbacks(t, &env)
	item := intake(t, f, env)
	tick(t, f)
	source := types.Delivery{DeliveryID: "sibling", EscalationID: item.ID, Channel: "t3", ChainIndex: 1}
	token, err := f.db.BeginDelivery(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	source.Status, source.Handle = types.DeliveryDelivered, "t3"
	if err := f.db.RecordDelivery(ctx, source); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.Resolve(ctx, item.ID, store.Resolution{Token: token, Text: "Yes"}); err != nil {
		t.Fatal(err)
	}
	if !relayed.Load() {
		t.Fatal("missing relay")
	}
	tick(t, f)
	// Replay a committed event as if the process stopped before cursor commit.
	if err := f.db.DeleteKV(ctx, "desk-cursor:operator"); err != nil {
		t.Fatal(err)
	}
	tick(t, f)
	tick(t, f)
	got := assertClosed(t, f, item.ID, types.ClosedResolved)
	if got.Text != "No" || got.Desk.Comment != "Not yet" || got.Desk.OptionID != "stop" {
		t.Fatal(got)
	}
	callbacks, err := f.db.ListCallbacks(ctx)
	if err != nil || len(callbacks) != 2 || callbacks[0].Payload.Escalation.Closed.Text != "Yes" || callbacks[1].Payload.Event != "answer.corrected" || callbacks[1].Payload.DeliveryID != "fix" || callbacks[1].Status != types.CallbackDone {
		t.Fatal(callbacks, err)
	}
}

func TestDeskSupersessionAndExpiry(t *testing.T) {
	var posts atomic.Int32
	f := anxFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/ws/asks" {
			t.Error(r.URL)
			return
		}
		if r.Method == "POST" {
			var a struct{ Supersedes string }
			if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
				t.Error(err)
			}
			n := posts.Add(1)
			if n == 1 && a.Supersedes != "" || n == 2 && a.Supersedes != "t1" {
				t.Errorf("ask %d supersedes %q", n, a.Supersedes)
			}
			fmt.Fprintf(w, `{"workspace_id":"ws","ask_id":"a%d","thread_id":"t%d"}`, n, n)
			return
		}
		io.WriteString(w, `{"asks":[{"ask_id":"a2","thread_id":"t2","expired":true}]}`)
	})
	old := intake(t, f, packet("old"))
	tick(t, f)
	env := packet("new")
	env.Supersedes = old.IdempotencyKey
	item := intake(t, f, env)
	tick(t, f)
	tick(t, f)
	assertClosed(t, f, old.ID, types.ClosedWithdrawn)
	// Desk's expired flag is display-only; acdm keeps the escalation open until
	// its own human-response window expires and withdraws it.
	got, err := f.db.GetEscalation(t.Context(), item.ID)
	if err != nil || got.Closed != nil || got.State != types.StateDelivered || posts.Load() != 2 {
		t.Fatal(got, err, posts.Load())
	}
}

func TestDeskReopenDecideAndTellEventSkipped(t *testing.T) {
	ctx := t.Context()
	var step atomic.Int32
	ch := feedConfig(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/ws/asks":
			if r.Method == "POST" {
				io.WriteString(w, `{"workspace_id":"ws","ask_id":"a1","thread_id":"t1"}`)
				return
			}
			io.WriteString(w, `{"asks":[{"ask_id":"a1","thread_id":"t1"}]}`)
		case "/v2/ws/events":
			after := r.URL.Query().Get("after")
			switch {
			case after == "0" && step.Load() == 1:
				io.WriteString(w, `{"events":[
					{"seq":1,"delivery_id":"tell1","workspace_id":"ws","ask_id":"","thread_id":"fyi1","kind":"resolve","version":2},
					{"seq":2,"delivery_id":"d1","workspace_id":"ws","ask_id":"a1","thread_id":"t1","kind":"decide","version":2,"proposal_revision":1,"answer":{"assurance":3,"option_id":"yes","response_text":"Yes"}}
				],"next_cursor":2}`)
			case after == "2" && step.Load() == 2:
				io.WriteString(w, `{"events":[
					{"seq":3,"delivery_id":"d2","workspace_id":"ws","ask_id":"a1","thread_id":"t1","kind":"decide","version":4,"proposal_revision":1,"answer":{"assurance":3,"option_id":"no","response_text":"No","comment":"Changed mind"}}
				],"next_cursor":3}`)
			default:
				fmt.Fprintf(w, `{"events":[],"next_cursor":%s}`, after)
			}
		default:
			t.Error(r.URL)
		}
	})
	f := deskFixture(t, t.TempDir(), cfg(), ch)
	env := packet("reopen-check")
	captureDeskCallbacks(t, &env)
	item := intake(t, f, env)
	tick(t, f)
	step.Store(1)
	tick(t, f)
	first := assertClosed(t, f, item.ID, types.ClosedResolved)
	if first.Text != "Yes" {
		t.Fatal(first)
	}
	step.Store(2)
	tick(t, f)
	tick(t, f)
	second := assertClosed(t, f, item.ID, types.ClosedResolved)
	if second.Text != "No" || second.Desk == nil || second.Desk.Comment != "Changed mind" {
		t.Fatal(second)
	}
	callbacks, err := f.db.ListCallbacks(ctx)
	if err != nil || len(callbacks) != 2 || callbacks[1].Payload.Phase != types.CallbackPhaseCorrected {
		t.Fatal(callbacks, err)
	}
}

func TestDeskWakeRunsImmediateSweep(t *testing.T) {
	sweeps := make(chan struct{}, 2)
	ch := feedConfig(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/ws/events" {
			t.Error(r.URL)
		}
		io.WriteString(w, `{"events":[],"next_cursor":0,"next_poll_ms":5000}`)
		sweeps <- struct{}{}
	})
	f := deskFixture(t, t.TempDir(), cfg(), ch)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- f.engine.Run(ctx, time.Hour, nil) }()
	for i := range 2 {
		select {
		case <-sweeps:
			if i == 0 {
				f.engine.WakeANX()
			}
		case <-ctx.Done():
			t.Fatal("missing immediate sweep")
		}
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestAttributionErrorDoesNotStallLaterDeskEvent(t *testing.T) {
	ctx := t.Context()
	var posts atomic.Int32
	var step atomic.Int32
	ch := feedConfig(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/ws/asks":
			if r.Method == "POST" {
				n := posts.Add(1)
				fmt.Fprintf(w, `{"workspace_id":"ws","ask_id":"a%d","thread_id":"t%d"}`, n, n)
				return
			}
			io.WriteString(w, `{"asks":[{"ask_id":"a1","thread_id":"t1"},{"ask_id":"a3","thread_id":"t3"}]}`)
		case "/v2/ws/asks/t2/relay":
			w.WriteHeader(http.StatusOK)
		case "/v2/ws/events":
			after := r.URL.Query().Get("after")
			switch {
			case after == "0" && step.Load() == 1:
				io.WriteString(w, `{"events":[
					{"seq":1,"delivery_id":"anon1","workspace_id":"ws","ask_id":"a1","thread_id":"t1","kind":"decide","version":2,"proposal_revision":1,"answer":{"assurance":3,"response_text":"Approve"}},
					{"seq":2,"delivery_id":"fix2","workspace_id":"ws","ask_id":"a2","thread_id":"t2","kind":"answer.corrected","version":3,"proposal_revision":1,"answer":{"assurance":3,"response_text":"No","human":"David"}},
					{"seq":3,"delivery_id":"ok3","workspace_id":"ws","ask_id":"a3","thread_id":"t3","kind":"decide","version":2,"proposal_revision":1,"answer":{"assurance":3,"response_text":"Ship","human":"David"}}
				],"next_cursor":3}`)
			default:
				fmt.Fprintf(w, `{"events":[],"next_cursor":%s}`, after)
			}
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	})
	f := deskFixture(t, t.TempDir(), cfg(), ch)

	env1 := packet("needs-attribution")
	env1.ApprovalRequirement = "human-signoff"
	captureDeskCallbacks(t, &env1)
	ask1 := intake(t, f, env1)

	env2 := packet("corrected-after-relay")
	captureDeskCallbacks(t, &env2)
	ask2 := intake(t, f, env2)

	env3 := packet("normal-decide")
	captureDeskCallbacks(t, &env3)
	ask3 := intake(t, f, env3)

	tick(t, f)

	// Resolve ask2 via sibling delivery so seq 2 arrives as answer.corrected.
	source := types.Delivery{DeliveryID: "sibling-2", EscalationID: ask2.ID, Channel: "t3", ChainIndex: 1}
	token, err := f.db.BeginDelivery(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	source.Status, source.Handle = types.DeliveryDelivered, "t3-2"
	if err := f.db.RecordDelivery(ctx, source); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.Resolve(ctx, ask2.ID, store.Resolution{Token: token, Text: "Yes"}); err != nil {
		t.Fatal(err)
	}

	step.Store(1)
	err = f.engine.Tick(ctx)
	if !errors.Is(err, store.ErrAnswerAttribution) {
		t.Fatalf("Tick error = %v, want ErrAnswerAttribution", err)
	}
	cursor, err := f.db.GetKV(ctx, "desk-cursor:operator")
	if err != nil || cursor != "3" {
		t.Fatalf("desk-cursor:operator = %q, err %v, want \"3\"", cursor, err)
	}
	if got1 := escalation(t, f, ask1.ID); got1.Closed != nil {
		t.Fatalf("approval ask without attribution closed unexpectedly: %+v", got1.Closed)
	}
	got2 := assertClosed(t, f, ask2.ID, types.ClosedResolved)
	if got2.Text != "No" || got2.By != "David" {
		t.Fatalf("ask2 after correction = %+v", got2)
	}
	got3 := assertClosed(t, f, ask3.ID, types.ClosedResolved)
	if got3.Text != "Ship" || got3.By != "David" {
		t.Fatalf("ask3 after normal decide = %+v", got3)
	}

	// Second tick should succeed cleanly and not duplicate the correction callback.
	tick(t, f)
	callbacks, err := f.db.ListCallbacks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var corrections int
	for _, c := range callbacks {
		if c.EscalationID == ask2.ID && strings.HasSuffix(c.CallbackID, ":answer.corrected:2") {
			corrections++
			if c.Status != types.CallbackDone {
				t.Fatalf("correction callback status = %s, want done", c.Status)
			}
		}
	}
	if corrections != 1 {
		t.Fatalf("correction callbacks for ask2 = %d, want 1 (all=%+v)", corrections, callbacks)
	}
}

func TestDeskPendingEventDefersPageButAllowsSnapshot(t *testing.T) {
	ctx := t.Context()
	var events atomic.Int32
	var hole atomic.Pointer[string]
	ch := feedConfig(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/ws/asks":
			if r.Method == http.MethodPost {
				io.WriteString(w, `{"workspace_id":"ws","ask_id":"a","thread_id":"t"}`)
				return
			}
			io.WriteString(w, `{"asks":[{"ask_id":"a","thread_id":"t","answer":{"assurance":3,"response_text":"Snapshot","human":"David"}}]}`)
		case "/v2/ws/events":
			id := hole.Load()
			if id == nil {
				io.WriteString(w, `{"events":[],"next_cursor":4}`)
				return
			}
			events.Add(1)
			fmt.Fprintf(w, `{"events":[
				{"seq":5,"workspace_id":"ws","ask_id":"pending","thread_id":"pending","kind":"decide","request_state":{"delivery_id":%q},"answer":{"assurance":3,"response_text":"Yes","human":"David"}},
				{"seq":6,"workspace_id":"ws","ask_id":"a","thread_id":"t","kind":"answer.corrected","delivery_id":"fix","version":3,"answer":{"assurance":3,"response_text":"Correction","human":"David"}}
			],"next_cursor":6}`, *id)
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	})
	f := deskFixture(t, t.TempDir(), cfg(), ch)
	live := intake(t, f, packet("snapshot"))
	tick(t, f)
	blocked := intake(t, f, packet("blocked"))
	retry := f.clock.Now().Add(2 * time.Minute)
	d := types.Delivery{DeliveryID: blocked.ID + ":delivery:0", EscalationID: blocked.ID, Channel: "operator", Status: types.DeliveryUncertain, NextRetryAt: &retry, Attempts: 1}
	if _, err := f.db.BeginDelivery(ctx, d); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RecordDelivery(ctx, d); err != nil {
		t.Fatal(err)
	}
	hole.Store(&d.DeliveryID)
	tick(t, f)
	cursor, err := f.db.GetKV(ctx, "desk-cursor:operator")
	if err != nil || cursor != "4" || events.Load() != 1 {
		t.Fatalf("cursor=%q events=%d err=%v", cursor, events.Load(), err)
	}
	if got := assertClosed(t, f, live.ID, types.ClosedResolved); got.Text != "Snapshot" {
		t.Fatal(got)
	}
	// One pending delivery must not pause the entire channel for 60s: the next tick polls immediately.
	f.clock.Advance(time.Second)
	tick(t, f)
	if events.Load() != 2 {
		t.Fatalf("events on next tick=%d, want 2", events.Load())
	}
}
