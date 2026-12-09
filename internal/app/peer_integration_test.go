package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/api"
	"github.com/Git-on-my-level/agent-condom/internal/app"
	"github.com/Git-on-my-level/agent-condom/internal/cli"
	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/peer"
	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func TestTwoNodePeerLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	root := t.TempDir()
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	t.Setenv("ACDM_PEER_FIXTURES", root)
	callback := script(t, root, "capture-callback", `cat >> "$1"`)
	script(t, root, "t3", `
case "$2" in
  list)
    if [ -f "$ACDM_PEER_FIXTURES/thread-packet" ]; then
      printf '%s\n' '[{"threadId":"sample-thread","title":"[DECIDE] Review"}]'
    else
      printf '%s\n' '[]'
    fi ;;
  start)
    cat > "$ACDM_PEER_FIXTURES/thread-packet.tmp"
    mv "$ACDM_PEER_FIXTURES/thread-packet.tmp" "$ACDM_PEER_FIXTURES/thread-packet"
    printf '%s\n' start >> "$ACDM_PEER_FIXTURES/thread-sends"
    printf '%s\n' '{"threadId":"sample-thread"}' ;;
  *) exit 11 ;;
esac
`)

	owner := newFleetFixture(t, ctx, root, "node-a")
	home := newFleetFixture(t, ctx, root, "node-b")
	fleetPath := filepath.Join(root, "fleet.toml")
	fleet := fmt.Sprintf(`
[[node]]
name = "node-a"
address = %q
public_key = %q
[[node]]
name = "node-b"
address = %q
public_key = %q
[alerts]
chain = ["alerts"]
[channel.remote]
home = "node-b"
driver = "exec"
argv = [%q, "-test.run=^TestChannelFixture$", "--", %q, "remote"]
max_per_24h = 1
ack_timeout = "2s"
[channel.capped]
home = "node-b"
driver = "exec"
argv = [%q, "-test.run=^TestChannelFixture$", "--", %q, "capped"]
max_per_24h = 1
ack_timeout = "2s"
[channel.thread]
home = "node-b"
driver = "t3"
ack_timeout = "2s"
[channel.local]
home = "*"
driver = "exec"
argv = [%q, "-test.run=^TestChannelFixture$", "--", %q, "local"]
ack_timeout = "2s"
[channel.alerts]
home = "*"
driver = "exec"
argv = [%q, "-test.run=^TestChannelFixture$", "--", %q, "alerts"]
ack_timeout = "2s"
[project.default]
mode = "live"
packet_template = "Review {{.Envelope.Question}}"
[[project.default.route]]
kind = "thread"
judge = false
chain = ["thread", "local"]
[[project.default.route]]
kind = "capped"
judge = false
chain = ["capped", "local"]
[[project.default.route]]
judge = false
chain = ["remote", "local"]
`, owner.address, owner.pin, home.address, home.pin, os.Args[0], home.dir, os.Args[0], home.dir, os.Args[0], owner.dir, os.Args[0], root)
	write(t, fleetPath, fleet)
	stopHome := home.start(fleetPath)
	stopOwner := owner.start(fleetPath)
	fleetStatus := func() []cli.FleetNode {
		return parse[[]cli.FleetNode](t, owner.command(fleetPath, 0, "status", "--fleet", "--json"))
	}
	status := fleetStatus()
	if len(status) != 2 || status[0].Status.Node != "node-a" || status[1].Status.Node != "node-b" ||
		status[0].Health == nil || !status[0].Health.OK || status[1].Health == nil || !status[1].Health.OK ||
		status[1].Health.Version != "test" || status[1].Error != "" || status[1].ConfigSkew {
		t.Fatalf("healthy fleet = %+v", status)
	}
	owner.command(fleetPath, 0, "doctor")
	ownerPeer := owner.peerClient(fleetPath, "node-b")

	submit := func(key, kind string) (types.Escalation, string) {
		t.Helper()
		env := envelope(key, "Review "+key)
		env.Kind = kind
		path := filepath.Join(root, key+".callback")
		env.Callback = &types.CallbackSpec{Type: types.CallbackExec, Argv: []string{callback, path}}
		item, created, err := owner.client.Submit(ctx, env)
		if err != nil || !created {
			t.Fatalf("submit %s: created=%t, err=%v", key, created, err)
		}
		return item, path
	}
	assertClosed := func(item types.Escalation, path, surface, decision string) {
		t.Helper()
		closed := owner.wait(item.ID, types.StateClosed).Closed
		if closed == nil || closed.State != types.ClosedResolved || closed.Text != decision || closed.Surface != surface {
			t.Fatalf("owner decision = %+v", closed)
		}
		eventually(t, func() bool {
			data, err := os.ReadFile(path)
			return err == nil && bytes.HasSuffix(data, []byte("\n"))
		})
		payload := parse[types.CallbackPayload](t, awaitFile(t, path))
		if payload.CallbackID != item.ID+":closed" || payload.Escalation.Closed.Text != decision {
			t.Fatalf("callback = %+v", payload)
		}
	}
	live, liveCallback := submit("online", "")
	owner.wait(live.ID, types.StateDelivered)
	packet := parse[types.DeliverRequest](t, awaitFile(t, filepath.Join(home.dir, live.ID+".json")))
	if packet.AnswerToken == "" || !strings.Contains(packet.RenderedPacket, packet.AnswerToken) {
		t.Fatal("home did not render its answer token")
	}
	onOwner := owner.command(fleetPath, 1, "resolve", live.ID, "--token", packet.AnswerToken, "--choice", "approve")
	if !strings.Contains(onOwner, "invalid answer token") {
		t.Fatalf("home token accepted on owner: %s", onOwner)
	}
	receipt := parse[api.DecideResult](t, home.command(fleetPath, 0, "resolve", live.ID,
		"--token", packet.AnswerToken, "--text", "approved online"))
	if receipt.Message != "recorded" {
		t.Fatalf("online receipt = %+v", receipt)
	}
	assertClosed(live, liveCallback, "remote", "approved online")

	// Deliveries on a homed channel spend the same daily budget in either
	// order, regardless of which node owns the escalation.
	localAfterPeer, _, err := home.client.Submit(ctx, envelope("local-after-peer", "Review the next request"))
	if err != nil {
		t.Fatal(err)
	}
	home.wait(localAfterPeer.ID, types.StateDeferred)
	localFirst := envelope("local-first", "Review the first request on a capped channel")
	localFirst.Kind = "capped"
	localItem, _, err := home.client.Submit(ctx, localFirst)
	if err != nil {
		t.Fatal(err)
	}
	home.wait(localItem.ID, types.StateDelivered)
	peerAfterLocal, _ := submit("peer-after-local", "capped")
	owner.wait(peerAfterLocal.ID, types.StateDeferred)

	asleep, asleepCallback := submit("asleep", "thread")
	owner.wait(asleep.ID, types.StateDelivered)
	thread := awaitFile(t, filepath.Join(root, "thread-packet"))
	_, tokenText, found := strings.Cut(thread, "--token ")
	fields := strings.Fields(tokenText)
	if !found || len(fields) == 0 {
		t.Fatal("remote thread is missing its resolve command")
	}
	token := strings.TrimSuffix(fields[0], "`.")
	stopOwner()
	if out := home.command(fleetPath, 1, "resolve", asleep.ID, "--token", "incorrect", "--choice", "approve"); !strings.Contains(out, "invalid answer token") {
		t.Fatalf("invalid home token result: %s", out)
	}
	resolveAsleep := func(text string) api.DecideResult {
		return parse[api.DecideResult](t, home.command(fleetPath, 0, "resolve", asleep.ID,
			"--token", token, "--text", text, "--remember", "Routine reviews may proceed"))
	}
	if receipt := resolveAsleep("approved offline"); receipt.Message != "recorded; owner node-a offline — will apply on return" {
		t.Fatalf("offline receipt = %+v", receipt)
	}
	resolveAsleep("replacement")
	home.clock.Advance(31 * time.Minute)
	deliveryID := asleep.ID + ":delivery:0"
	alertPath := filepath.Join(root, "owner_offline:"+deliveryID+".json")
	alert := parse[types.DeliverRequest](t, awaitFile(t, alertPath))
	if !strings.Contains(alert.RenderedPacket, "node-a") || alert.AnswerToken != "" {
		t.Fatalf("offline alert = %+v", alert)
	}

	stopHome()
	db, err := store.Open(ctx, store.Options{DataDir: home.data, Node: "node-b", Clock: home.clock})
	if err != nil {
		t.Fatal(err)
	}
	pending, pendingErr := db.ListPendingAnswers(ctx, "node-a")
	closeErr := db.Close()
	if pendingErr != nil || closeErr != nil || len(pending) != 1 || pending[0].EscalationID != asleep.ID ||
		pending[0].Text != "approved offline" || pending[0].ForwardedAt != nil {
		t.Fatalf("persisted pending answers = %+v, read error %v, close error %v", pending, pendingErr, closeErr)
	}
	skewPath := filepath.Join(root, "skew.toml")
	write(t, skewPath, strings.Replace(fleet, "[alerts]", "[alerts]\nrepeat_h = 9", 1))
	stopHome = home.start(skewPath)
	// Wait for a failed push after the home restart to put the row into
	// backoff again. Its clock stays frozen so only an owner pull can close it.
	if receipt := resolveAsleep("replacement after restart"); !strings.Contains(receipt.Message, "owner node-a offline") {
		t.Fatalf("home retry receipt = %+v", receipt)
	}
	stopOwner = owner.start(fleetPath)
	assertClosed(asleep, asleepCallback, "thread", "approved offline")
	rules, err := owner.client.ListRules(ctx)
	// The online answer was resolved without --remember, so it is recorded as
	// an automatic precedent; the offline answer keeps its explicit rule.
	explicit, automatic := 0, 0
	for _, rule := range rules {
		switch {
		case rule.RuleText == "Routine reviews may proceed":
			explicit++
		case strings.HasPrefix(rule.RuleText, "Prior human decision on "):
			automatic++
		}
	}
	if err != nil || len(rules) != 2 || explicit != 1 || automatic != 1 {
		t.Fatalf("rules after offline resolution = %+v, %v", rules, err)
	}
	skewAlert := parse[types.DeliverRequest](t, awaitFile(t, filepath.Join(root, "config_skew:node-b.json")))
	if !strings.Contains(skewAlert.RenderedPacket, "node-b") || skewAlert.AnswerToken != "" ||
		!fleetStatus()[1].ConfigSkew {
		t.Fatalf("config skew alert = %+v", skewAlert)
	}
	if out := owner.command(fleetPath, 1, "doctor"); !strings.Contains(out, "failed  peer.node-b.config_hash") {
		t.Fatalf("doctor did not detect skew: %s", out)
	}

	home.clock.Advance(6 * time.Minute)
	pendingRequest, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"https://"+home.address+"/v1/pending-answers?owner=node-a", nil)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		resp, err := ownerPeer.Do(pendingRequest)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		var answers []types.PendingAnswer
		return resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&answers) == nil && len(answers) == 0
	})
	stopHome()
	status = fleetStatus()
	if len(status) != 2 || status[0].Health == nil || !status[0].Health.OK ||
		status[1].Status.Node != "node-b" || !strings.Contains(status[1].Error, "unreachable") {
		t.Fatalf("fleet with stopped home = %+v", status)
	}
	if out := owner.command(fleetPath, 1, "doctor"); !strings.Contains(out, "failed  peer.node-b.health") {
		t.Fatalf("doctor did not detect outage: %s", out)
	}
	owner.clock.Advance(3 * time.Second)
	fallback, localCallback := submit("fallback", "")
	local := parse[types.DeliverRequest](t, awaitFile(t, filepath.Join(owner.dir, fallback.ID+".json")))
	if local.DeliveryID != fallback.ID+":delivery:1" || local.AnswerToken == "" {
		t.Fatalf("local fallback = %+v", local)
	}
	owner.command(fleetPath, 0, "resolve", fallback.ID, "--token", local.AnswerToken, "--text", "approved locally")
	assertClosed(fallback, localCallback, "local", "approved locally")
	stopOwner()
	if lines := strings.Count(awaitFile(t, asleepCallback), "\n"); lines != 1 {
		t.Fatalf("replayed answer fired %d callbacks", lines)
	}
	if sends := awaitFile(t, filepath.Join(root, "thread-sends")); sends != "start\n" {
		t.Fatalf("remote delivery repeated: %q", sends)
	}
}

type fleetFixture struct {
	t                       *testing.T
	ctx                     context.Context
	dir, data, address, pin string
	nodePath                string
	client                  *api.Client
	clock                   *types.FakeClock
}

func newFleetFixture(t *testing.T, ctx context.Context, root, name string) fleetFixture {
	t.Helper()
	f := fleetFixture{t: t, ctx: ctx, dir: filepath.Join(root, name), clock: types.NewFakeClock(time.Now())}
	f.nodePath = filepath.Join(f.dir, "node.toml")
	f.data = filepath.Join(f.dir, "data")
	starterPath := filepath.Join(f.dir, "config.toml")
	f.command(starterPath, 0, "init", "--name", name)
	cfg, err := config.LoadConfig(starterPath)
	if err != nil {
		t.Fatal(err)
	}
	f.pin = cfg.Nodes[0].PublicKey
	// Keep both listeners reserved until the node configuration is written.
	local, remote := fleetPort(t), fleetPort(t)
	f.address = remote.Addr().String()
	write(t, f.nodePath, fmt.Sprintf("name = %q\ndata_dir = %q\nlisten_local = %q\nlisten_peer = %q\n",
		name, f.data, local.Addr(), f.address))
	f.client, err = api.NewClient(local.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_ = local.Close()
	_ = remote.Close()
	return f
}

func fleetPort(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func (f fleetFixture) run(ctx context.Context, cfg string, args ...string) (int, string) {
	var output bytes.Buffer
	code := cli.Run(ctx, args, cli.Deps{
		Out: &output, Err: &output, NodePath: f.nodePath, ConfigPath: cfg,
		Runtime: app.Runtime{Clock: f.clock, TickInterval: 15 * time.Millisecond, PeerTickInterval: 50 * time.Millisecond, Version: "test"},
	})
	return code, output.String()
}

func (f fleetFixture) command(cfg string, want int, args ...string) string {
	f.t.Helper()
	code, output := f.run(f.ctx, cfg, args...)
	if code != want {
		f.t.Fatalf("%s: exit %d, want %d, output %q", args[0], code, want, output)
	}
	return output
}

func (f fleetFixture) peerClient(path, remote string) *http.Client {
	f.t.Helper()
	cfg, err := config.LoadConfig(path)
	if err != nil {
		f.t.Fatal(err)
	}
	pins, err := peer.NewPins(cfg.Nodes)
	if err != nil {
		f.t.Fatal(err)
	}
	identity, err := peer.LoadIdentity(f.dir)
	if err != nil {
		f.t.Fatal(err)
	}
	tlsConfig, err := pins.ClientTLS(identity, remote)
	if err != nil {
		f.t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: tlsConfig}, Timeout: 2 * time.Second}
	f.t.Cleanup(client.CloseIdleConnections)
	return client
}

func (f fleetFixture) start(cfg string) func() {
	f.t.Helper()
	ctx, cancel := context.WithCancel(f.ctx)
	done := make(chan string, 1)
	go func() {
		code, output := f.run(ctx, cfg, "serve")
		done <- fmt.Sprintf("%d %s", code, output)
	}()
	stopped := false
	stop := func() {
		f.t.Helper()
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case result := <-done:
			if result != "0 " {
				f.t.Errorf("serve exited: %s", result)
			}
		case <-time.After(7 * time.Second):
			f.t.Error("serve did not shut down")
		}
	}
	f.t.Cleanup(stop)
	eventually(f.t, func() bool {
		health, err := f.client.Health(ctx)
		return err == nil && health.OK
	})
	return stop
}

func (f fleetFixture) wait(id string, state types.EscalationState) types.Escalation {
	f.t.Helper()
	var item types.Escalation
	eventually(f.t, func() bool {
		var err error
		item, err = f.client.Get(f.ctx, id, 0)
		return err == nil && item.State == state
	})
	return item
}
