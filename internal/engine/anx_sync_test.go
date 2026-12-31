package engine_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

func anxFixture(t *testing.T, handler http.HandlerFunc) fixture {
	t.Helper()
	options := cfg()
	ch := deskConfig(t, handler)
	return deskFixture(t, t.TempDir(), options, ch)
}

func deskFixture(t *testing.T, dir string, options *config.Config, ch config.ChannelConfig) fixture {
	t.Helper()
	options.Channels = map[string]config.ChannelConfig{"operator": ch}
	f := setup(t, dir, options, judgment(types.OutcomeEscalate))
	d, err := driver.NewDriver(ch, driver.Dependencies{})
	if err != nil {
		t.Fatal(err)
	}
	local := router.NewLocal("node", options, map[string]types.Driver{"operator": d}, f.db, f.clock)
	f.engine, err = engine.New(f.db, judgment(types.OutcomeEscalate), localRouter{local}, engine.Options{Config: options, Clock: f.clock})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func mockMultica(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("OUT", filepath.Join(dir, "comments"))
	if err := os.WriteFile(filepath.Join(dir, "multica"), []byte(`#!/bin/sh
set -eu
case "$2" in
get) echo '{"identifier":"SCA-123","assignee_type":"agent","assignee_id":"owner-id"}' ;;
comment)
  echo "$@" >> "$OUT"
  cat >> "$OUT" ;;
*) exit 1 ;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
}

func TestANXAnswerWakesMulticaOnce(t *testing.T) {
	mockMultica(t)
	f := anxFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			io.WriteString(w, `{"workspace_id":"ws","ask_id":"a","thread_id":"t"}`)
			return
		}
		io.WriteString(w, `{"asks":[{"ask_id":"a","thread_id":"t","answer":{"assurance":3,"response_text":"Wait for QA","human":"David"}}]}`)
	})
	env := packet("anx-decision")
	env.ExternalRef = "multica:SCA-123"
	item := intake(t, f, env)
	for range 3 {
		tick(t, f)
	}
	closed := assertClosed(t, f, item.ID, types.ClosedResolved)
	body, err := os.ReadFile(os.Getenv("OUT"))
	if err != nil || closed.Choice != "Wait for QA" || strings.Count(string(body), "Wait for QA") != 1 ||
		!strings.Contains(string(body), "comment add SCA-123 --content-stdin --idempotency-key "+closed.DeliveryID) ||
		!strings.Contains(string(body), "[@Owner](mention://agent/owner-id)") || strings.Contains(string(body), "Wrong issue") {
		t.Fatalf("callback %q, closed %+v, err %v", body, closed, err)
	}
}

func deskConfig(t *testing.T, h http.HandlerFunc) config.ChannelConfig {
	return feedConfig(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/ws/events" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		h(w, r)
	})
}

func feedConfig(t *testing.T, h http.HandlerFunc) config.ChannelConfig {
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	t.Setenv("ACDM_ANX_TOKEN", "test")
	return config.ChannelConfig{Driver: "anx_desk", Home: "*", Options: map[string]any{"base_url": s.URL, "workspace": "ws", "sync_external": true}}
}

func TestT3Relay(t *testing.T) {
	var calls atomic.Int32
	f := anxFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/ws/asks":
			io.WriteString(w, `{"workspace_id":"ws","ask_id":"a","thread_id":"t"}`)
		case "/v2/ws/asks/t/relay":
			var data map[string]any
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&data) != nil || data["answer"] != "Hold" || data["evidence"] != "https://t3.example/123" || data["version"] != float64(0) {
				t.Errorf("relay %v", data)
			}
			if calls.Add(1) == 1 {
				w.WriteHeader(503)
			}
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	})
	item := intake(t, f, packet("relay"))
	tick(t, f)
	ctx := t.Context()
	source := types.Delivery{DeliveryID: "sibling", EscalationID: item.ID, Channel: "t3", ChainIndex: 1}
	token, err := f.db.BeginDelivery(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	source.Status, source.Handle, source.URL = types.DeliveryDelivered, "123", "https://t3.example/123"
	if err := f.db.RecordDelivery(ctx, source); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.Resolve(ctx, item.ID, store.Resolution{Token: token, Text: "Hold"}); err != nil {
		t.Fatal(err)
	}
	tick(t, f)
	if calls.Load() != 1 {
		t.Fatalf("relay retried before backoff: %d calls", calls.Load())
	}
	f.clock.Advance(30 * time.Second)
	tick(t, f)
	if calls.Load() != 2 {
		t.Fatal(calls.Load())
	}
}

func TestDeskSnapshotFollowUpWakesMulticaOnce(t *testing.T) {
	mockMultica(t)
	f := anxFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			io.WriteString(w, `{"workspace_id":"ws","ask_id":"a","thread_id":"t"}`)
			return
		}
		io.WriteString(w, `{"asks":[{"ask_id":"a","thread_id":"t","version":4,"pending_follow_up":{"body":"Which hosts?","version":4}}]}`)
	})
	env := packet("anx-question")
	env.ExternalRef = "multica:SCA-123"
	env.Evidence = map[string]any{"supports_replies": true}
	item := intake(t, f, env)
	for range 4 {
		tick(t, f)
	}
	if got := escalation(t, f, item.ID); got.Closed != nil {
		t.Fatal(got)
	}
	data, err := os.ReadFile(os.Getenv("OUT"))
	body := string(data)
	if err != nil || strings.Count(body, "Which hosts?") != 1 || strings.Contains(body, "decided") ||
		!strings.Contains(body, "[@Owner](mention://agent/owner-id)") ||
		!strings.Contains(body, "acdm reply "+item.ID+" --version 4") ||
		!strings.Contains(body, "--idempotency-key "+item.ID+":delivery:0:follow_up:4") {
		t.Fatalf("callback %q, err %v", body, err)
	}
}
