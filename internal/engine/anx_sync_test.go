package engine_test

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/driver"
	"github.com/Git-on-my-level/agent-condom/internal/engine"
	"github.com/Git-on-my-level/agent-condom/internal/router"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func anxFixture(t *testing.T, run driver.CommandRunner, enabled bool) fixture {
	t.Helper()
	options := cfg()
	ch := config.ChannelConfig{Driver: "anx", Home: "*", Options: map[string]any{"sync_external": enabled}}
	options.Channels = map[string]config.ChannelConfig{"operator": ch}
	f := setup(t, t.TempDir(), options, judgment(types.OutcomeEscalate))
	d, err := driver.NewDriver(ch, driver.Dependencies{Runner: run})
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

func TestANXAnswerWakesMulticaOnce(t *testing.T) {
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
	f := anxFixture(t, func(_ context.Context, args []string, _ io.Reader) ([]byte, error) {
		switch args[2] {
		case "ask":
			return []byte(`{"ok":true,"result":{"ask_id":"ev_119"}}`), nil
		case "inbox":
			return []byte(`{"ok":true,"result":{"items":[{"ask_id":"event:ev_other","status":"answered","answer":{"outcome":"answered","text":"Wrong issue"}},{"ask_id":"event:ev_119","status":"answered","answer":{"outcome":"answered","text":"Wait for QA","responder":"David"}}]}}`), nil
		}
		t.Fatalf("unexpected %q", args)
		return nil, nil
	}, true)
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

func TestANXExternalClosure(t *testing.T) {
	for _, tc := range []struct {
		name, state   string
		enabled, want bool
	}{
		{"merged", "MERGED", true, true}, {"closed", "CLOSED", true, true}, {"issue", "done", true, true},
		{"open", "OPEN", true, false}, {"disabled", "MERGED", false, false}, {"superseded", "MERGED", true, false}, {"answered", "MERGED", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const url = "https://github.com/owner/repo/pull/119"
			var checks, replies int
			var delivery string
			f := anxFixture(t, func(_ context.Context, args []string, _ io.Reader) ([]byte, error) {
				switch args[0] {
				case "gh":
					checks++
					if args[3] != url {
						t.Fatal(args)
					}
					return fmt.Appendf(nil, `{"state":%q,"url":%q}`, tc.state, url), nil
				case "multica":
					checks++
					return []byte(`{"identifier":"SCA-123","status_category":"done"}`), nil
				}
				switch args[2] {
				case "ask":
					return []byte(`{"ok":true,"result":{"ask_id":"event:ev_119"}}`), nil
				case "inbox":
					return []byte(`{"ok":true,"result":{"items":[{"ask_id":"event:ev_119","status":"open"}]}}`), nil
				case "thread":
					id, status := "item", "open"
					if tc.name == "superseded" {
						id = "other"
					}
					if tc.name == "answered" {
						status = "answered"
					}
					return fmt.Appendf(nil, `{"ok":true,"result":{"thread":{"ref":"thread:original","open_inbox_item_id":%q},"entries":[{"kind":"proposal","id":"ev_119","status":%q,"inbox_item_id":"item","details":"acdm delivery_id: %s"}]}}`, id, status, delivery), nil
				case "reply":
					replies++
					want := url + " was " + strings.ToLower(tc.state) + "."
					if tc.name == "issue" {
						want = "Multica SCA-123 is done."
					}
					if !slices.Equal(args[3:], []string{"thread:original", want, "--resolve"}) {
						t.Fatal(args)
					}
					return []byte(`{"ok":true}`), nil
				}
				t.Fatalf("unexpected %q", args)
				return nil, nil
			}, tc.enabled)
			env := packet("merge")
			env.SubjectKey = "github:pr:owner/repo#119"
			if tc.name == "issue" {
				env.SubjectKey = "multica:SCA-123"
			}
			item := intake(t, f, env)
			delivery = item.ID + ":delivery:0"
			for range 3 {
				tick(t, f)
			}
			if tc.want {
				closed := assertClosed(t, f, item.ID, types.ClosedAnsweredElsewhere)
				if replies != 1 || closed.Reason == "" || closed.Choice != "" {
					t.Fatal(closed, replies)
				}
			} else if replies != 0 || escalation(t, f, item.ID).Closed != nil {
				t.Fatal("unexpected closure")
			}
			if checks > 1 || (checks == 1) != tc.enabled {
				t.Fatalf("checks %d", checks)
			}
		})
	}
}
