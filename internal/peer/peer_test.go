package peer

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/driver"
	"github.com/Git-on-my-level/agent-condom/internal/engine"
	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

type testNode struct {
	config.Node
	identity tls.Certificate
}

func generateTestIdentity(t *testing.T, name string) (certPEM, keyPEM []byte, identity tls.Certificate) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    now.Add(-5 * time.Minute),
		NotAfter:     now.Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
	}
	certDER, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	identity, err = tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	return certPEM, keyPEM, identity
}

func makeNode(t *testing.T, name string) testNode {
	t.Helper()
	_, _, identity := generateTestIdentity(t, name)
	return testNode{
		Node:     config.Node{Name: name, PublicKey: EncodePublicKey(identity.Leaf.PublicKey.(ed25519.PublicKey))},
		identity: identity,
	}
}

func makePins(t *testing.T, nodes ...config.Node) *Pins {
	t.Helper()
	pins, err := NewPins(nodes)
	if err != nil {
		t.Fatal(err)
	}
	return pins
}

func makeClient(t *testing.T, local testNode, pins *Pins, nodes ...config.Node) *Client {
	t.Helper()
	client, err := NewClient(local.Name, nodes, pins, local.identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func startPeer(t *testing.T, node testNode, pins *Pins, handler http.Handler) *httptest.Server {
	t.Helper()
	return startPeerAt(t, node, pins, handler, "")
}

func startPeerAt(t *testing.T, node testNode, pins *Pins, handler http.Handler, address string) *httptest.Server {
	t.Helper()
	s := httptest.NewUnstartedServer(handler)
	if address != "" {
		_ = s.Listener.Close()
		listener, err := net.Listen("tcp", address)
		if err != nil {
			t.Fatal(err)
		}
		s.Listener = listener
	}
	s.TLS = pins.ServerTLS(node.identity)
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}

func closedAddress(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return address
}

func TestDeliverLostResponseIsUncertain(t *testing.T) {
	owner, home := makeNode(t, "owner"), makeNode(t, "home")
	pins := makePins(t, owner.Node, home.Node)
	var completed atomic.Int32
	srv := startPeer(t, home, pins, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Error(err)
			return
		}
		completed.Add(1)
		// Simulate losing the connection after the home accepted delivery,
		// before the owner received any response headers.
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = conn.Close()
	}))
	home.Address = srv.URL
	ch := config.ChannelConfig{Home: home.Name, AckTimeout: "2s"}
	req := types.DeliverRequest{DeliveryID: "delivery-1", EscalationID: "owner-example"}
	driver := NewHTTPPeerDriver(makeClient(t, owner, pins, home.Node), "remote", ch, nil)
	if _, err := driver.Deliver(t.Context(), req); !errors.Is(err, types.ErrUncertain) || completed.Load() != 1 {
		t.Fatalf("lost response: completed=%d, error=%v", completed.Load(), err)
	}

	home.Address = closedAddress(t)
	driver = NewHTTPPeerDriver(makeClient(t, owner, pins, home.Node), "remote", ch, nil)
	if _, err := driver.Deliver(t.Context(), req); !errors.Is(err, types.ErrTransient) {
		t.Fatalf("refused connection: %v", err)
	}
}

func fakeClock() *types.FakeClock {
	return types.NewFakeClock(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
}

func openStore(t *testing.T, name string, clock types.Clock) *store.Store {
	t.Helper()
	db, err := store.Open(t.Context(), store.Options{DataDir: t.TempDir(), Node: name, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestLoadIdentityAndParsePublicKey(t *testing.T) {
	dir := t.TempDir()
	certPEM, keyPEM, want := generateTestIdentity(t, "home")
	keyPath := filepath.Join(dir, "node.key")
	if err := os.WriteFile(filepath.Join(dir, "node.crt"), certPEM, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadIdentity(dir); err == nil {
		t.Fatal("accepted world-readable node.key")
	}
	if err := os.Chmod(keyPath, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := LoadIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	pub := want.Leaf.PublicKey.(ed25519.PublicKey)
	if !pub.Equal(got.Leaf.PublicKey) {
		t.Fatal("loaded identity key mismatch")
	}
	pin := EncodePublicKey(pub)
	if parsed, err := ParsePublicKey(pin); err != nil || !parsed.Equal(pub) {
		t.Fatalf("ParsePublicKey(base64) = %v, %v", parsed, err)
	}
	if parsed, err := ParsePublicKey(hex.EncodeToString(pub)); err != nil || !parsed.Equal(pub) {
		t.Fatalf("ParsePublicKey(hex) = %v, %v", parsed, err)
	}
	for _, invalid := range []string{"", "rsa:AAAA", "ed25519:AAAA", pin + "!"} {
		if _, err := ParsePublicKey(invalid); err == nil {
			t.Fatalf("accepted invalid pin %q", invalid)
		}
	}
}

func TestMTLSAuthenticatesConfiguredName(t *testing.T) {
	home, owner := makeNode(t, "home"), makeNode(t, "owner")
	unpinned, retired := makeNode(t, "unknown"), makeNode(t, "retired")
	retired.Retired = true
	pins := makePins(t, home.Node, owner.Node, retired.Node, config.Node{Name: "enrolling"})
	s := startPeer(t, home, pins, NewServer(ServerOptions{Node: home.Name, Pins: pins}))
	home.Address = s.URL
	for _, tc := range []struct {
		name  string
		cert  tls.Certificate
		valid bool
	}{
		{"pinned", owner.identity, true},
		{"unpinned", unpinned.identity, false},
		{"retired", retired.identity, false},
		{"no certificate", tls.Certificate{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local := testNode{Node: owner.Node, identity: tc.cert}
			client := makeClient(t, local, pins, home.Node)
			var health types.PeerHealth
			err := client.request(t.Context(), home.Name, http.MethodGet, "/v1/health", nil, &health)
			if tc.valid {
				if err != nil || health.Node != home.Name || !health.OK || health.ChannelsHomed == nil {
					t.Fatalf("health = %+v, %v", health, err)
				}
			} else if err == nil {
				t.Fatal("unexpectedly authenticated")
			}
		})
	}
	// This address presents a known certificate, but for the wrong node.
	wrong := unpinned.Node
	wrong.Address = home.Address
	client := makeClient(t, owner, makePins(t, home.Node, owner.Node, wrong), wrong)
	var health types.PeerHealth
	if err := client.request(t.Context(), wrong.Name, http.MethodGet, "/v1/health", nil, &health); err == nil {
		t.Fatal("accepted a different peer's pinned cert")
	}
}

type localDrivers map[string]types.Driver

func (d localDrivers) LocalDriver(channel string) types.Driver { return d[channel] }

type testDriver struct {
	mu      sync.Mutex
	handles map[string]string
	open    map[string]bool
	token   string
	last    types.DeliverRequest
}

func newTestDriver() *testDriver {
	return &testDriver{handles: map[string]string{}, open: map[string]bool{}}
}

func (d *testDriver) Deliver(ctx context.Context, req types.DeliverRequest) (types.DeliverResponse, error) {
	switch req.DeliveryID {
	case "transient":
		return types.DeliverResponse{}, types.ErrTransient
	case "rejected":
		return types.DeliverResponse{}, fmt.Errorf("%w: %w", types.ErrPermanent, types.ErrRejected)
	case "bounce":
		return types.DeliverResponse{}, &types.BounceError{Missing: []string{"include at least 2 concrete clickable options"}}
	case "permanent":
		return types.DeliverResponse{}, types.ErrPermanent
	case "uncertain":
		return types.DeliverResponse{}, types.ErrUncertain
	case "timeout":
		<-ctx.Done()
		return types.DeliverResponse{}, ctx.Err()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.token, d.last = req.AnswerToken, req
	if owner, remote := AuthenticatedPeer(ctx); remote {
		if owner == "" || req.AnswerToken == "" || req.AnswerToken == "owner-token" || strings.Contains(req.RenderedPacket, "owner-token") {
			return types.DeliverResponse{}, fmt.Errorf("%w: invalid local dispatch", types.ErrPermanent)
		}
	}
	handle := req.ExistingHandle
	if handle == "" {
		handle = "handle-" + req.DeliveryID
	}
	d.open[handle] = true
	d.handles[req.DeliveryID] = handle
	return types.DeliverResponse{Status: types.DeliveryDelivered, Handle: handle}, nil
}

func (d *testDriver) Find(_ context.Context, req types.FindRequest) (types.FindResponse, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if handle, ok := d.handles[req.DeliveryID]; ok {
		return types.FindResponse{Handle: &handle}, nil
	}
	return types.FindResponse{}, nil
}

func (d *testDriver) Withdraw(_ context.Context, req types.WithdrawRequest) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.open, req.Handle)
	return nil
}

func (d *testDriver) OpenCount(context.Context, types.OpenCountRequest) (types.OpenCountResponse, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return types.OpenCountResponse{Open: len(d.open)}, nil
}

func (d *testDriver) Poll(_ context.Context, req types.PollRequest) (types.PollResponse, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := types.PollResponse{Results: make(map[string]types.PollResult)}
	for _, handle := range req.Handles {
		if d.open[handle] {
			out.Results[handle] = types.PollResult{State: types.PollOpen}
		}
	}
	return out, nil
}

func TestRemoteDriverContractAndSkew(t *testing.T) {
	ctx := t.Context()
	owner, home := makeNode(t, "owner"), makeNode(t, "home")
	pins := makePins(t, owner.Node, home.Node)
	clock := fakeClock()
	db := openStore(t, owner.Name, clock)
	homeDB := openStore(t, home.Name, clock)
	channel := config.ChannelConfig{Home: home.Name, MaxOpen: 1, Options: map[string]any{"source": "home"}}
	local := newTestDriver()
	daily := config.ChannelConfig{Home: home.Name, MaxPer24H: 1}
	channels := map[string]config.ChannelConfig{"remote": channel, "daily": daily, "moved": {Home: owner.Name}}
	dispatch := NewHomeDispatch(home.Name, channels, localDrivers{"remote": local, "daily": newTestDriver()}, homeDB, clock)
	handler := NewServer(ServerOptions{
		Node: home.Name, Version: "test", ConfigHash: "old", Pins: pins,
		Channels: channels, Drivers: dispatch,
	})
	var wireTokenSeen atomic.Bool
	s := startPeer(t, home, pins, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/driver/remote/deliver" {
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			if strings.Contains(string(raw), "owner-token") || strings.Contains(string(raw), "answer_token") {
				wireTokenSeen.Store(true)
			}
			r.Body = io.NopCloser(strings.NewReader(string(raw)))
		}
		handler.ServeHTTP(w, r)
	}))
	home.Address = s.URL
	client := makeClient(t, owner, pins, home.Node)
	driver := NewHTTPPeerDriver(client, "remote", channel, nil)

	req := types.DeliverRequest{
		DeliveryID: "one", EscalationID: "owner-example", Envelope: types.Envelope{Subject: &types.Subject{Key: "same"}},
		Options: map[string]any{"source": "caller"}, AnswerToken: "owner-token", RenderedPacket: "Proceed? owner-token",
	}
	delivered, err := driver.Deliver(ctx, req)
	if err != nil || delivered.Status != types.DeliveryDelivered || delivered.Handle == "" || wireTokenSeen.Load() {
		t.Fatalf("deliver = %+v, %v, token on wire = %v", delivered, err, wireTokenSeen.Load())
	}
	local.mu.Lock()
	homeToken := local.token
	local.mu.Unlock()
	if homeToken == "" || strings.Contains(fmt.Sprint(delivered), homeToken) {
		t.Fatal("surface token was missing or exposed")
	}
	req.DeliveryID = "two"
	deduped, err := driver.Deliver(ctx, req)
	if err != nil || deduped != delivered {
		t.Fatalf("subject dedupe = %+v, %v", deduped, err)
	}
	req.DeliveryID, req.Envelope.Subject = "three", nil
	deferred, err := driver.Deliver(ctx, req)
	if err != nil || deferred.Status != types.DeliveryDeferred {
		t.Fatalf("cap = %+v, %v", deferred, err)
	}
	lookup, err := driver.Find(ctx, types.FindRequest{DeliveryID: "one"})
	if err != nil || lookup.Handle == nil || *lookup.Handle != delivered.Handle {
		t.Fatalf("find = %+v, %v", lookup, err)
	}
	count, err := driver.OpenCount(ctx, types.OpenCountRequest{})
	if err != nil || count.Open != 1 {
		t.Fatalf("open_count = %+v, %v", count, err)
	}
	poll, err := driver.Poll(ctx, types.PollRequest{Handles: []string{delivered.Handle}})
	if err != nil || poll.Results[delivered.Handle].State != types.PollOpen {
		t.Fatalf("poll = %+v, %v", poll, err)
	}
	if err := driver.Withdraw(ctx, types.WithdrawRequest{Handle: delivered.Handle}); err != nil {
		t.Fatal(err)
	}
	count, err = driver.OpenCount(ctx, types.OpenCountRequest{})
	if err != nil || count.Open != 0 {
		t.Fatalf("open_count after withdrawal = %+v, %v", count, err)
	}

	dailyDriver := NewHTTPPeerDriver(client, "daily", daily, nil)
	for i, want := range []types.DeliveryStatus{types.DeliveryDelivered, types.DeliveryDeferred} {
		request := types.DeliverRequest{DeliveryID: fmt.Sprint(i), EscalationID: "owner-example"}
		out, err := dailyDriver.Deliver(ctx, request)
		if err != nil || out.Status != want {
			t.Fatalf("daily cap: delivery %d = %+v, %v, want %s", i, out, err, want)
		}
	}

	for _, tc := range []struct {
		id   string
		want error
	}{
		{"rejected", types.ErrRejected}, {"permanent", types.ErrPermanent}, {"transient", types.ErrTransient}, {"uncertain", types.ErrUncertain},
	} {
		if _, err := driver.Deliver(ctx, types.DeliverRequest{DeliveryID: tc.id, EscalationID: "owner-example"}); !errors.Is(err, tc.want) {
			t.Fatalf("%s mapping got %v, want %v", tc.id, err, tc.want)
		}
	}
	var bounceErr *types.BounceError
	if _, err := driver.Deliver(ctx, types.DeliverRequest{DeliveryID: "bounce", EscalationID: "owner-example"}); !errors.As(err, &bounceErr) || len(bounceErr.Missing) != 1 || bounceErr.Missing[0] != "include at least 2 concrete clickable options" {
		t.Fatalf("bounce mapping got %v", err)
	}
	bounded, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancel()
	if _, err := driver.Deliver(bounded, types.DeliverRequest{DeliveryID: "timeout", EscalationID: "owner-example"}); !errors.Is(err, types.ErrUncertain) {
		t.Fatalf("timeout mapping: %v", err)
	}
	peerHTTP := client.peers[home.Name].client
	bad, err := http.NewRequestWithContext(ctx, http.MethodPost, s.URL+"/v1/driver/moved/deliver", strings.NewReader("malformed"))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := peerHTTP.Do(bad)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var failure map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&failure); resp.StatusCode != 404 || failure["error"] != "unknown_channel" || err != nil {
		t.Fatalf("config skew response = %d, %v, %v", resp.StatusCode, failure, err)
	}
	moved := NewHTTPPeerDriver(client, "moved", channel, nil)
	if _, err := moved.Deliver(ctx, req); !errors.Is(err, types.ErrPermanent) {
		t.Fatalf("unknown_channel mapping: %v", err)
	}
	var publications []types.AlertRecord
	peerAlerts := NewPeerAlerts(db, func(_ context.Context, alert types.AlertRecord) error {
		publications = append(publications, alert)
		return nil
	})
	monitor := NewPeerMonitor(client, "new", clock, peerAlerts)
	if err := monitor.Check(ctx); err != nil {
		t.Fatal(err)
	}
	health := monitor.Health(home.Name)
	alert, err := db.GetAlert(ctx, AlertConfigSkew+":"+home.Name)
	if !health.Skew || !health.LastSuccess.Equal(clock.Now()) || err != nil || !alert.Active ||
		alert.LastAlertAt == nil || len(publications) != 1 || publications[0].Condition != AlertConfigSkew {
		t.Fatalf("skew = %+v, alert = %+v, %v", health, alert, err)
	}
	clock.Advance(20 * time.Second)
	if monitor.IsDeaf(home.Name, 10*time.Second) {
		t.Fatal("a successful health probe expired before the next scheduled probe")
	}
	aligned := NewPeerMonitor(client, "old", clock, db)
	if err := aligned.Check(ctx); err != nil {
		t.Fatal(err)
	}
	alert, err = db.GetAlert(ctx, AlertConfigSkew+":"+home.Name)
	if err != nil || alert.Active {
		t.Fatalf("skew alert after config convergence = %+v, %v", alert, err)
	}
}

func TestRemoteT3ThreadReuseIsOwnerScoped(t *testing.T) {
	ctx := t.Context()
	first, second, home := makeNode(t, "first"), makeNode(t, "second"), makeNode(t, "home")
	pins := makePins(t, first.Node, second.Node, home.Node)
	clock := fakeClock()
	db := openStore(t, home.Name, clock)
	channel := config.ChannelConfig{Home: home.Name, Driver: "t3"}
	channels := map[string]config.ChannelConfig{"remote": channel}
	surface := newTestDriver()
	dispatch := NewHomeDispatch(home.Name, channels, localDrivers{"remote": surface}, db, clock)
	server := startPeer(t, home, pins, NewServer(ServerOptions{
		Node: home.Name, Pins: pins, Channels: channels, Drivers: dispatch,
	}))
	home.Address = server.URL
	a := NewHTTPPeerDriver(makeClient(t, first, pins, home.Node), "remote", channel, nil)
	b := NewHTTPPeerDriver(makeClient(t, second, pins, home.Node), "remote", channel, nil)
	req := types.DeliverRequest{
		DeliveryID: "one", EscalationID: "first-example",
		Envelope: types.Envelope{
			Question: "Proceed?",
			Subject:  &types.Subject{Key: "same", URL: "https://example.com/decision"},
		},
	}
	initial, err := a.Deliver(ctx, req)
	if err != nil || initial.Handle == "" {
		t.Fatalf("first delivery = %+v, %v", initial, err)
	}
	req.DeliveryID = "two"
	req.Envelope.PreferredHandle = initial.Handle
	reused, err := a.Deliver(ctx, req)
	if err != nil || reused.Handle != initial.Handle {
		t.Fatalf("same-owner delivery = %+v, %v", reused, err)
	}
	req.DeliveryID, req.EscalationID = "three", "second-example"
	separate, err := b.Deliver(ctx, req)
	if err != nil || separate.Handle == "" || separate.Handle == initial.Handle {
		t.Fatalf("other-owner delivery = %+v, %v", separate, err)
	}
	surface.mu.Lock()
	outgoing := surface.last
	surface.mu.Unlock()
	if outgoing.ExistingHandle != "" || outgoing.Envelope.PreferredHandle != "" || outgoing.Envelope.Subject != nil ||
		!strings.Contains(outgoing.RenderedPacket, "https://example.com/decision") {
		t.Fatal("cross-owner fallback lookup was enabled or packet subject was lost")
	}
}

type evaluateFunc func(context.Context, engine.EvaluationRequest) (types.Judged, error)

func (fn evaluateFunc) Evaluate(ctx context.Context, req engine.EvaluationRequest) (types.Judged, error) {
	return fn(ctx, req)
}

type testRouter map[string]types.Driver

func (r testRouter) Deliver(ctx context.Context, channel string, req engine.RouteRequest) (types.DeliverResponse, error) {
	return r[channel].Deliver(ctx, req.DeliverRequest)
}

func (r testRouter) Find(ctx context.Context, channel string, req types.FindRequest) (types.FindResponse, error) {
	return r[channel].Find(ctx, req)
}

func (r testRouter) Withdraw(ctx context.Context, channel string, req types.WithdrawRequest) error {
	return r[channel].Withdraw(ctx, req)
}

func (r testRouter) Alert(context.Context, string, engine.AlertNotification) error { return nil }

func TestDeafPeerAllowsZeroPeerRouting(t *testing.T) {
	ctx := t.Context()
	owner, home := makeNode(t, "owner"), makeNode(t, "home")
	home.Address = closedAddress(t)
	pins := makePins(t, owner.Node, home.Node)
	client := makeClient(t, owner, pins, home.Node)
	clock := fakeClock()
	db := openStore(t, owner.Name, clock)
	remote := config.ChannelConfig{Home: home.Name, AckTimeout: "10s"}
	monitor := NewPeerMonitor(client, "hash", clock, db)
	driver := NewHTTPPeerDriver(client, "remote", remote, monitor)
	if err := monitor.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if monitor.IsDeaf(home.Name, 10*time.Second) {
		t.Fatal("a new peer should get an acknowledgement window")
	}
	if _, err := driver.Deliver(ctx, types.DeliverRequest{}); !errors.Is(err, types.ErrTransient) {
		t.Fatalf("connection error mapping: %v", err)
	}
	clock.Advance(10 * time.Second)
	if !driver.Deaf() {
		t.Fatal("peer driver did not report a deaf peer")
	}
	if _, err := driver.Deliver(ctx, types.DeliverRequest{}); !errors.Is(err, types.ErrPermanent) {
		t.Fatalf("deaf peer did not skip: %v", err)
	}
	cfg := &config.Config{
		Nodes:    []config.Node{owner.Node, home.Node},
		Channels: map[string]config.ChannelConfig{"remote": remote, "local": {Home: "*"}},
		Alerts:   config.AlertsConfig{Chain: []string{"local"}},
		Projects: map[string]config.ProjectConfig{"default": {
			Mode: config.ModeLive, Routes: []config.Route{{Chain: []string{"remote", "local"}}},
		}},
	}
	if err := config.Validate(cfg, owner.Name); err != nil {
		t.Fatal(err)
	}
	project := cfg.Projects["default"]
	project.Routes[0].Chain = []string{"remote"}
	if err := config.Validate(cfg, owner.Name); err == nil || !strings.Contains(err.Error(), "R2") {
		t.Fatalf("remote-only fallback validation: %v", err)
	}
	project.Routes[0].Chain = []string{"remote", "local"}

	local := newTestDriver()
	eval := evaluateFunc(func(_ context.Context, req engine.EvaluationRequest) (types.Judged, error) {
		switch req.Escalation.Envelope.Question {
		case "automatic":
			return types.Judged{Outcome: types.OutcomeAutoAnswer, Decision: "ready"}, nil
		case "bounce":
			return types.Judged{Outcome: types.OutcomeBounce, Decision: "missing information"}, nil
		default:
			return types.Judged{Outcome: types.OutcomeEscalate}, nil
		}
	})
	eng, err := engine.New(db, eval, testRouter{"remote": driver, "local": local}, engine.Options{Config: cfg, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	ids := make(map[string]string)
	for _, q := range []string{"automatic", "bounce", "human"} {
		item, err := eng.Intake(ctx, types.Envelope{IdempotencyKey: q, Project: "default", Question: q})
		if err != nil {
			t.Fatal(err)
		}
		ids[q] = item.Escalation.ID
	}
	if err := eng.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	deliveries, err := db.ListDeliveries(ctx, ids["human"])
	if err != nil || len(deliveries) != 2 || deliveries[0].Status != types.DeliveryFailed ||
		deliveries[1].Status != types.DeliveryDelivered {
		t.Fatalf("local fallback = %+v, %v", deliveries, err)
	}
	local.mu.Lock()
	token := local.token
	local.mu.Unlock()
	if _, err := eng.Resolve(ctx, ids["human"], store.Resolution{Token: token, Text: "local answer"}); err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]types.ClosedState{
		"automatic": types.ClosedAutoAnswered, "bounce": types.ClosedBounced, "human": types.ClosedResolved,
	} {
		item, err := db.GetEscalation(ctx, ids[q])
		if err != nil || item.Closed == nil || item.Closed.State != want {
			t.Fatalf("%s closed state = %+v, %v", q, item.Closed, err)
		}
	}
}

type decisionRecorder struct {
	mu      sync.Mutex
	applied int
	closed  *types.ClosedInfo
}

func (d *decisionRecorder) ResolvePeerAnswer(_ context.Context, home string, answer types.PendingAnswer) error {
	if home != "home" || answer.EscalationID != "owner-example" {
		return types.ErrPermanent
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed != nil {
		return &store.AlreadyClosedError{Closed: *d.closed}
	}
	d.applied++
	d.closed = &types.ClosedInfo{DeliveryID: answer.DeliveryID, Surface: answer.Surface, Text: answer.Text}
	return nil
}

func TestSleepingOwnerAnswerRecovery(t *testing.T) {
	ctx := t.Context()
	owner, home, other := makeNode(t, "owner"), makeNode(t, "home"), makeNode(t, "other")
	owner.Address = closedAddress(t)
	pins := makePins(t, owner.Node, home.Node, other.Node)
	clock := fakeClock()
	dir := t.TempDir()
	openHome := func() *store.Store {
		t.Helper()
		db, err := store.Open(ctx, store.Options{DataDir: dir, Node: home.Name, Clock: clock})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	db := openHome()
	homeClient := makeClient(t, home, pins, owner.Node)
	relay := NewAnswerRelay(homeClient, db, nil, clock)
	channel := config.ChannelConfig{Home: home.Name}
	channels := map[string]config.ChannelConfig{"remote": channel}
	surface := newTestDriver()
	drivers := localDrivers{"remote": surface}
	dispatch := NewHomeDispatch(home.Name, channels, drivers, db, clock)
	deliveryServer := startPeer(t, home, pins, NewServer(ServerOptions{
		Node: home.Name, Pins: pins, Channels: channels, Drivers: dispatch,
	}))
	home.Address = deliveryServer.URL
	ownerOutbound := makeClient(t, owner, pins, home.Node)
	delivery := NewHTTPPeerDriver(ownerOutbound, "remote", channel, nil)
	if out, err := delivery.Deliver(ctx, types.DeliverRequest{
		DeliveryID: "one", EscalationID: "owner-example",
	}); err != nil || out.Status != types.DeliveryDelivered {
		t.Fatalf("deliver remote decision: %+v, %v", out, err)
	}
	surface.mu.Lock()
	token := surface.token
	surface.mu.Unlock()
	deliveryServer.Close()
	// The stored hash must authorize the decision after rebuilding dispatch.
	dispatch = NewHomeDispatch(home.Name, channels, drivers, db, clock)
	answer := types.PendingAnswer{Text: "approved", By: "reviewer"}
	if _, err := dispatch.Resolve(ctx, relay, "owner-example", "wrong-token", answer); !errors.Is(err, store.ErrInvalidToken) {
		t.Fatalf("invalid local token: %v", err)
	}
	message, err := dispatch.Resolve(ctx, relay, "owner-example", token, answer)
	if err != nil || message != "recorded; owner owner offline — will apply on return" {
		t.Fatalf("resolve offline = %q, %v", message, err)
	}
	answer.Text = "attempt to replace first answer"
	if _, err := dispatch.Resolve(ctx, relay, "owner-example", token, answer); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openHome()
	var publications []types.AlertRecord
	peerAlerts := NewPeerAlerts(db, func(_ context.Context, alert types.AlertRecord) error {
		publications = append(publications, alert)
		return nil
	})
	relay = NewAnswerRelay(homeClient, peerAlerts, nil, clock)
	pending, err := db.ListPendingAnswers(ctx, owner.Name)
	if err != nil || len(pending) != 1 || pending[0].Text != "approved" || pending[0].ForwardedAt != nil {
		t.Fatalf("pending after home restart = %+v, %v", pending, err)
	}

	clock.Advance(offlineAlertAfter - time.Second)
	if err := relay.RetryPendingAnswers(ctx); err != nil {
		t.Fatal(err)
	}
	alerts, err := db.DueAlerts(ctx)
	if err != nil || len(alerts) != 0 {
		t.Fatalf("early alert = %+v, %v", alerts, err)
	}
	clock.Advance(time.Second)
	if err := relay.RetryPendingAnswers(ctx); err != nil {
		t.Fatal(err)
	}
	alerts, err = db.DueAlerts(ctx)
	if err != nil || len(alerts) != 0 || len(publications) != 1 || publications[0].Condition != AlertOwnerOffline {
		t.Fatalf("30m alert publications = %+v, due = %+v, %v", publications, alerts, err)
	}

	homeServer := startPeer(t, home, pins, NewServer(ServerOptions{Node: home.Name, Pins: pins, Pending: db}))
	home.Address = homeServer.URL
	otherClient := makeClient(t, other, pins, home.Node)
	var stolen []types.PendingAnswer
	var status *responseError
	err = otherClient.request(ctx, home.Name, http.MethodGet, "/v1/pending-answers?owner=owner", nil, &stolen)
	if !errors.As(err, &status) || status.status != http.StatusForbidden {
		t.Fatalf("read another owner's pending answers: %v", err)
	}

	resolver := &decisionRecorder{}
	ownerHandler := NewServer(ServerOptions{Node: owner.Name, Pins: pins, Resolver: resolver})
	var pushCalls atomic.Int32
	startPeerAt(t, owner, pins, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/decide" {
			pushCalls.Add(1)
		}
		ownerHandler.ServeHTTP(w, r)
	}), owner.Address)

	ownerClient := makeClient(t, owner, pins, home.Node)
	ownerRelay := NewAnswerRelay(ownerClient, nil, resolver, clock)
	if err := relay.RetryPendingAnswers(ctx); err != nil || pushCalls.Load() != 0 {
		t.Fatalf("observed push before retry was due: %d, %v", pushCalls.Load(), err)
	}
	if err := ownerRelay.PullPendingAnswers(ctx); err != nil {
		t.Fatal(err)
	}
	if err := ownerRelay.PullPendingAnswers(ctx); err != nil {
		t.Fatal(err)
	}
	clock.Advance(5 * time.Minute)
	if err := relay.RetryPendingAnswers(ctx); err != nil || pushCalls.Load() != 1 {
		t.Fatalf("push after owner restart = %d, %v", pushCalls.Load(), err)
	}
	answer.DeliveryID, answer.Surface = "two", "other-surface"
	answer.OwnerNode, answer.EscalationID = owner.Name, "owner-example"
	message, err = relay.RecordRemoteAnswer(ctx, answer)
	if err != nil || message != "not applied: already decided on remote" {
		t.Fatalf("losing surface = %q, %v", message, err)
	}
	resolver.mu.Lock()
	applied, closed := resolver.applied, resolver.closed
	resolver.mu.Unlock()
	if applied != 1 || closed.DeliveryID != "one" || closed.Text != "approved" {
		t.Fatalf("owner applied %d times: %+v", applied, closed)
	}
	pending, err = db.ListPendingAnswers(ctx, owner.Name)
	if err != nil || len(pending) != 0 {
		t.Fatalf("unacknowledged answers = %+v, %v", pending, err)
	}
	alerts, err = db.DueAlerts(ctx)
	if err != nil || len(alerts) != 0 {
		t.Fatalf("alert remained after acknowledgement = %+v, %v", alerts, err)
	}
}

func TestFleetStatusFanout(t *testing.T) {
	owner, home, stalled := makeNode(t, "owner"), makeNode(t, "home"), makeNode(t, "stalled")
	pins := makePins(t, owner.Node, home.Node, stalled.Node)
	clock := fakeClock()
	db := openStore(t, home.Name, clock)
	stallStarted := make(chan struct{})
	liveStarted := make(chan struct{})
	slow := startPeer(t, stalled, pins, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(stallStarted)
		<-r.Context().Done()
	}))
	homeHandler := NewServer(ServerOptions{Node: home.Name, Pins: pins, Status: db})
	live := startPeer(t, home, pins, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/status" {
			close(liveStarted)
		}
		select {
		case <-stallStarted:
			homeHandler.ServeHTTP(w, r)
		case <-r.Context().Done():
		}
	}))
	home.Address, stalled.Address = live.URL, slow.URL
	client := makeClient(t, owner, pins, home.Node, stalled.Node)
	monitor := NewPeerMonitor(client, "hash", clock, nil)
	status := monitor.FleetStatus(t.Context())
	if len(status) != 2 || status[0].Node != home.Name || status[0].Unreachable || status[0].Status == nil ||
		!reflect.DeepEqual(status[1], FleetNodeStatus{Node: stalled.Name, Unreachable: true}) {
		t.Fatalf("fleet status = %+v", status)
	}
	select {
	case <-liveStarted:
	default:
		t.Fatal("did not query the live peer")
	}
}

func TestCountRemoteSendsExcludesLocalOwner(t *testing.T) {
	now := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
	since := now.Add(-24 * time.Hour)
	receipts := map[string]homeReceipt{
		"local-1":  {Owner: "node-a", Attempted: now.Add(-time.Hour)},
		"remote-1": {Owner: "node-b", Attempted: now.Add(-time.Hour)},
		"old-1":    {Owner: "node-b", Attempted: now.Add(-25 * time.Hour)},
		"notify-1": {Owner: "node-b", Notification: true, Attempted: now.Add(-time.Hour)},
	}
	if got := countRemoteSends(receipts, "node-a", since, ""); got != 1 {
		t.Fatalf("countRemoteSends = %d, want 1 (excluding local owner)", got)
	}
}

func TestRemoteANXHomeClampsHumanWindow(t *testing.T) {
	ctx := t.Context()
	agent, home := makeNode(t, "agent"), makeNode(t, "home")
	pins := makePins(t, agent.Node, home.Node)
	clock := fakeClock()
	db := openStore(t, home.Name, clock)
	channel := config.ChannelConfig{Home: home.Name, Driver: "anx"}
	channels := map[string]config.ChannelConfig{"remote": channel}
	surface := newTestDriver()
	dispatch := NewHomeDispatch(home.Name, channels, localDrivers{"remote": surface}, db, clock)
	server := startPeer(t, home, pins, NewServer(ServerOptions{
		Node: home.Name, Pins: pins, Channels: channels, Drivers: dispatch,
	}))
	home.Address = server.URL
	proxy := NewHTTPPeerDriver(makeClient(t, agent, pins, home.Node), "remote", channel, nil)
	deadline := clock.Now().Add(10 * time.Minute)
	req := types.DeliverRequest{
		DeliveryID: "one", EscalationID: "agent-example",
		Envelope: types.Envelope{Question: "Proceed?", Deadline: &deadline},
	}
	if out, err := proxy.Deliver(ctx, req); err != nil || out.Handle == "" {
		t.Fatalf("delivery = %+v, %v", out, err)
	}
	surface.mu.Lock()
	outgoing := surface.last
	surface.mu.Unlock()
	if outgoing.HumanBy == nil || outgoing.HumanBy.Before(clock.Now().Add(24*time.Hour)) {
		t.Fatalf("HumanBy = %v, want >= now+24h", outgoing.HumanBy)
	}
}

func TestHomeDriverNoticeOnInboxDoesNotDuplicateAndOpenCountTimeoutIsTransient(t *testing.T) {
	ctx := t.Context()
	clock := fakeClock()
	db := openStore(t, "home", clock)
	inboxDir := filepath.Join(t.TempDir(), "inbox")
	inboxCfg := config.ChannelConfig{
		Home:    "home",
		Driver:  "inbox",
		Options: map[string]any{"dir": inboxDir, "_channel": "inbox", "packet_template": "Remote: {{.Envelope.Question}}"},
	}
	inboxDrv, err := driver.NewDriver(inboxCfg, driver.Dependencies{Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	cappedErr := &errOpenCountDriver{err: fmt.Errorf("%w: timeout", types.ErrUncertain)}
	cappedCfg := config.ChannelConfig{Home: "home", Driver: "exec", MaxOpen: 1}
	home := NewHomeDispatch("home", map[string]config.ChannelConfig{
		"inbox":  inboxCfg,
		"capped": cappedCfg,
	}, localDrivers{"inbox": inboxDrv, "capped": cappedErr}, db, clock)

	peerCtx := context.WithValue(ctx, peerNameKey{}, "owner")
	const notice = "Alert: undeliverable\ndetails"
	if _, err := home.LocalDriver("inbox").Deliver(peerCtx, types.DeliverRequest{
		DeliveryID: "rem-notice-1", EscalationID: "owner-1",
		Envelope: types.Envelope{Project: "default", Question: "Ship?"},
		Notice:   notice, Notification: true,
		Options: inboxCfg.Options,
	}); err != nil {
		t.Fatal(err)
	}
	items, err := driver.ReadInboxItems(inboxDir)
	if err != nil || len(items) != 1 {
		t.Fatalf("ReadInboxItems = %+v, %v", items, err)
	}
	if n := strings.Count(items[0].Packet, notice); n != 1 {
		t.Fatalf("remote inbox notice appeared %d times:\n%s", n, items[0].Packet)
	}
	if !strings.Contains(items[0].Packet, "Remote: Ship?") {
		t.Fatalf("remote inbox lost packet_template:\n%s", items[0].Packet)
	}

	_, err = home.LocalDriver("capped").Deliver(peerCtx, types.DeliverRequest{
		DeliveryID: "rem-cap-1", EscalationID: "owner-2",
		Envelope: types.Envelope{Project: "default", Question: "Ship?"},
	})
	if !errors.Is(err, types.ErrTransient) || errors.Is(err, types.ErrUncertain) {
		t.Fatalf("remote OpenCount timeout = %v, want ErrTransient (not ErrUncertain)", err)
	}
}

type errOpenCountDriver struct {
	testDriver
	err error
}

func (d *errOpenCountDriver) OpenCount(context.Context, types.OpenCountRequest) (types.OpenCountResponse, error) {
	return types.OpenCountResponse{}, d.err
}

func TestHTTPPeerDriverReadOnlyTimeoutAndClientErrors(t *testing.T) {
	owner, home := makeNode(t, "owner"), makeNode(t, "home")
	pins := makePins(t, owner.Node, home.Node)
	var status atomic.Int32
	status.Store(http.StatusRequestEntityTooLarge)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/open_count"):
			writeError(w, http.StatusGatewayTimeout, "uncertain")
		case strings.HasSuffix(r.URL.Path, "/find"):
			writeError(w, http.StatusBadRequest, "invalid_json")
		case strings.HasSuffix(r.URL.Path, "/deliver"):
			writeError(w, int(status.Load()), "driver_error")
		default:
			writeJSON(w, http.StatusOK, map[string]any{})
		}
	}))
	srv.TLS = pins.ServerTLS(home.identity)
	srv.StartTLS()
	defer srv.Close()

	home.Address = srv.URL
	client := makeClient(t, owner, pins, home.Node)
	ch := config.ChannelConfig{Home: home.Name, AckTimeout: "1s"}
	drv := NewHTTPPeerDriver(client, "remote", ch, nil)

	if _, err := drv.OpenCount(t.Context(), types.OpenCountRequest{}); !errors.Is(err, types.ErrTransient) || errors.Is(err, types.ErrUncertain) {
		t.Fatalf("OpenCount 504 = %v, want ErrTransient", err)
	}
	if _, err := drv.Find(t.Context(), types.FindRequest{DeliveryID: "d1"}); !errors.Is(err, types.ErrPermanent) {
		t.Fatalf("Find 400 = %v, want ErrPermanent", err)
	}
	if _, err := drv.Deliver(t.Context(), types.DeliverRequest{DeliveryID: "d1", EscalationID: "e1"}); !errors.Is(err, types.ErrPermanent) {
		t.Fatalf("Deliver 413 = %v, want ErrPermanent", err)
	}
	for _, tc := range []struct {
		code int
		want error
	}{
		{401, types.ErrPermanent}, {403, types.ErrPermanent},
		{409, types.ErrTransient}, {429, types.ErrTransient}, {500, types.ErrTransient},
	} {
		status.Store(int32(tc.code))
		_, err := drv.Deliver(t.Context(), types.DeliverRequest{DeliveryID: "d1", EscalationID: "e1"})
		if !errors.Is(err, tc.want) || errors.Is(err, types.ErrPermanent) != (tc.want == types.ErrPermanent) {
			t.Fatalf("Deliver %d = %v, want %v", tc.code, err, tc.want)
		}
	}
}

func TestAnswerRelayOwnerErrors(t *testing.T) {
	for _, code := range []int{422, 503} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			ctx := t.Context()
			owner, home := makeNode(t, "owner"), makeNode(t, "home")
			pins := makePins(t, owner.Node, home.Node)
			var posts atomic.Int32
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/decide" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				posts.Add(1)
				writeError(w, code, "invalid_answer")
			}))
			srv.TLS = pins.ServerTLS(owner.identity)
			srv.StartTLS()
			defer srv.Close()
			owner.Address = srv.URL
			client := makeClient(t, home, pins, owner.Node)
			clock := fakeClock()
			db := openStore(t, home.Name, clock)
			relay := NewAnswerRelay(client, db, nil, clock)
			ans := types.PendingAnswer{DeliveryID: "d1", EscalationID: "e1", OwnerNode: owner.Name, Choice: "approve", RecordedAt: clock.Now()}
			if err := db.AddPendingAnswer(ctx, ans); err != nil {
				t.Fatal(err)
			}
			msg, err := relay.forward(ctx, ans.DeliveryID)
			if err != nil || posts.Load() != 1 {
				t.Fatalf("forward = %q, %v, posts=%d", msg, err, posts.Load())
			}
			if code == 503 {
				if _, err := relay.forward(ctx, ans.DeliveryID); err != nil || posts.Load() != 1 {
					t.Fatalf("early retry: %v, posts=%d", err, posts.Load())
				}
				clock.Advance(5 * time.Minute)
				if err := relay.RetryPendingAnswers(ctx); err != nil || posts.Load() != 2 {
					t.Fatalf("due retry: %v, posts=%d", err, posts.Load())
				}
				return
			}
			if msg != "recorded; owner rejected the answer" {
				t.Fatal(msg)
			}
			if err := NewAnswerRelay(client, db, nil, clock).RetryPendingAnswers(ctx); err != nil || posts.Load() != 1 {
				t.Fatalf("restart: %v, posts=%d", err, posts.Load())
			}
			pending, err := db.ListPendingAnswers(ctx, owner.Name)
			if err != nil || len(pending) != 0 {
				t.Fatal(pending, err)
			}
			alerts, err := db.DueAlerts(ctx)
			if err != nil || len(alerts) != 1 || alerts[0].Condition != "answer_rejected" || alerts[0].ID != "answer_rejected:d1" || !reflect.DeepEqual(alerts[0].ObjectIDs, []string{owner.Name, "e1", "d1"}) {
				t.Fatal(alerts, err)
			}
		})
	}
}

func TestAnswerRelayForwardCanceledContextDoesNotPenalizeBackoff(t *testing.T) {
	owner, home := makeNode(t, "owner"), makeNode(t, "home")
	owner.Address = closedAddress(t)
	pins := makePins(t, owner.Node, home.Node)
	client := makeClient(t, home, pins, owner.Node)
	clock := fakeClock()
	db := openStore(t, home.Name, clock)
	relay := NewAnswerRelay(client, db, nil, clock)

	ans := types.PendingAnswer{
		DeliveryID: "d-cancel", OwnerNode: owner.Name, EscalationID: "e-cancel",
		Choice: "approve", RecordedAt: clock.Now(),
	}
	if err := db.AddPendingAnswer(t.Context(), ans); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := relay.forward(canceled, ans.DeliveryID); !errors.Is(err, context.Canceled) {
		t.Fatalf("forward(canceled) = %v, want context.Canceled", err)
	}
	if _, penalized := relay.retries[ans.DeliveryID]; penalized {
		t.Fatalf("canceled context populated retry backoff: %+v", relay.retries[ans.DeliveryID])
	}
}

type pollTimeoutDriver struct {
	*testDriver
	deliverCalls int
	pollCalls    int
	pollBlock    bool
}

func (d *pollTimeoutDriver) Deliver(ctx context.Context, req types.DeliverRequest) (types.DeliverResponse, error) {
	d.deliverCalls++
	return d.testDriver.Deliver(ctx, req)
}

func (d *pollTimeoutDriver) Poll(ctx context.Context, req types.PollRequest) (types.PollResponse, error) {
	d.pollCalls++
	if d.pollBlock {
		<-ctx.Done()
		return types.PollResponse{}, ctx.Err()
	}
	return d.testDriver.Poll(ctx, req)
}

func TestHomeDriverANXDoesNotReuseHandleOrBypassMaxOpen(t *testing.T) {
	ctx := t.Context()
	clock := fakeClock()
	db := openStore(t, "home", clock)
	drv := &pollTimeoutDriver{testDriver: newTestDriver()}
	cfg := config.ChannelConfig{Home: "home", Driver: "anx", MaxOpen: 1}
	home := NewHomeDispatch("home", map[string]config.ChannelConfig{"anx": cfg}, localDrivers{"anx": drv}, db, clock)

	peerCtx := context.WithValue(ctx, peerNameKey{}, "owner")
	env := types.Envelope{Project: "default", Question: "First?", Subject: &types.Subject{Key: "pr:1"}}
	first, err := home.LocalDriver("anx").Deliver(peerCtx, types.DeliverRequest{
		DeliveryID: "anx-1", EscalationID: "owner-1", Envelope: env,
	})
	if err != nil || first.Status != types.DeliveryDelivered {
		t.Fatalf("first ANX deliver = %+v, %v", first, err)
	}

	// A second same-subject ask on ANX must enforce MaxOpen and never reuse the first ask handle.
	env.Question = "Second?"
	second, err := home.LocalDriver("anx").Deliver(peerCtx, types.DeliverRequest{
		DeliveryID: "anx-2", EscalationID: "owner-2", Envelope: env,
	})
	if err != nil || second.Status != types.DeliveryDeferred || second.DeferredBy != "max_open" {
		t.Fatalf("second same-subject ANX deliver = %+v, %v; want deferred by max_open", second, err)
	}
	if drv.pollCalls != 0 {
		t.Fatalf("ANX deliver called Poll %d times, want 0", drv.pollCalls)
	}
}

func TestHomeDriverActiveHandlePollDeadlineAndRawOpenCountDeadlineAreTransient(t *testing.T) {
	ctx := t.Context()
	clock := fakeClock()
	db := openStore(t, "home", clock)
	drv := &pollTimeoutDriver{testDriver: newTestDriver()}
	rawDeadlineDrv := &errOpenCountDriver{err: context.DeadlineExceeded}
	home := NewHomeDispatch("home", map[string]config.ChannelConfig{
		"chat":   {Home: "home", Driver: "exec"},
		"capped": {Home: "home", Driver: "exec", MaxOpen: 1},
	}, localDrivers{"chat": drv, "capped": rawDeadlineDrv}, db, clock)

	peerCtx := context.WithValue(ctx, peerNameKey{}, "owner")
	env := types.Envelope{Project: "default", Question: "First?", Subject: &types.Subject{Key: "sub-1"}}
	if _, err := home.LocalDriver("chat").Deliver(peerCtx, types.DeliverRequest{
		DeliveryID: "chat-1", EscalationID: "owner-1", Envelope: env,
	}); err != nil {
		t.Fatal(err)
	}
	deliveriesBefore := drv.deliverCalls
	drv.pollBlock = true
	callCtx, cancel := context.WithTimeout(peerCtx, 15*time.Millisecond)
	defer cancel()
	if _, err := home.LocalDriver("chat").Deliver(callCtx, types.DeliverRequest{
		DeliveryID: "chat-2", EscalationID: "owner-2", Envelope: env,
	}); !errors.Is(err, types.ErrTransient) || errors.Is(err, types.ErrUncertain) {
		t.Fatalf("Poll deadline deliver = %v, want ErrTransient (not ErrUncertain)", err)
	}
	if drv.deliverCalls != deliveriesBefore {
		t.Fatalf("Deliver called after Poll deadline: got %d, want %d", drv.deliverCalls, deliveriesBefore)
	}
	receipts, err := home.load(ctx, "chat")
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := receipts["chat-2"]; exists {
		t.Fatalf("Poll deadline saved an uncertain receipt: %+v", receipts["chat-2"])
	}

	if _, err := home.LocalDriver("capped").Deliver(peerCtx, types.DeliverRequest{
		DeliveryID: "cap-raw", EscalationID: "owner-3",
		Envelope: types.Envelope{Project: "default", Question: "Ship?"},
	}); !errors.Is(err, types.ErrTransient) || errors.Is(err, types.ErrUncertain) {
		t.Fatalf("raw OpenCount DeadlineExceeded = %v, want ErrTransient (not ErrUncertain)", err)
	}
}

type emptyFindDriver struct {
	*testDriver
	failDeliver bool
}

func (d *emptyFindDriver) Deliver(ctx context.Context, req types.DeliverRequest) (types.DeliverResponse, error) {
	if d.failDeliver {
		return types.DeliverResponse{}, types.ErrUncertain
	}
	return d.testDriver.Deliver(ctx, req)
}

func (d *emptyFindDriver) Find(context.Context, types.FindRequest) (types.FindResponse, error) {
	empty := ""
	return types.FindResponse{Handle: &empty}, nil
}

func TestHomeDriverEmptyFindHandleDoesNotReturnEmptyDelivery(t *testing.T) {
	ctx := t.Context()
	clock := fakeClock()
	db := openStore(t, "home", clock)
	drv := &emptyFindDriver{testDriver: newTestDriver(), failDeliver: true}
	home := NewHomeDispatch("home", map[string]config.ChannelConfig{
		"chat": {Home: "home", Driver: "exec"},
	}, localDrivers{"chat": drv}, db, clock)
	peerCtx := context.WithValue(ctx, peerNameKey{}, "owner")
	req := types.DeliverRequest{
		DeliveryID: "d-empty-find", EscalationID: "owner-1",
		Envelope: types.Envelope{Project: "default", Question: "Ship?"},
	}
	if _, err := home.LocalDriver("chat").Deliver(peerCtx, req); !errors.Is(err, types.ErrUncertain) {
		t.Fatalf("initial uncertain deliver = %v, want ErrUncertain", err)
	}
	found, err := home.LocalDriver("chat").Find(peerCtx, types.FindRequest{DeliveryID: req.DeliveryID})
	if err != nil || found.Handle != nil {
		t.Fatalf("Find with empty underlying handle = %+v, %v; want nil Handle", found, err)
	}
	// Retrying within the 10-minute window must still return ErrUncertain, never an empty DeliverResponse with nil error.
	if out, err := home.LocalDriver("chat").Deliver(peerCtx, req); !errors.Is(err, types.ErrUncertain) {
		t.Fatalf("retry Deliver with empty Find handle = %+v, %v; want ErrUncertain", out, err)
	}
}

func TestHomeDispatchResolveConcurrentWithWithdraw(t *testing.T) {
	ctx := t.Context()
	owner, homeNode := makeNode(t, "owner"), makeNode(t, "home")
	owner.Address = closedAddress(t)
	pins := makePins(t, owner.Node, homeNode.Node)
	clock := fakeClock()
	db := openStore(t, homeNode.Name, clock)
	client := makeClient(t, homeNode, pins, owner.Node)
	relay := NewAnswerRelay(client, db, nil, clock)
	surface := newTestDriver()
	home := NewHomeDispatch(homeNode.Name, map[string]config.ChannelConfig{
		"remote": {Home: homeNode.Name, Driver: "exec"},
	}, localDrivers{"remote": surface}, db, clock)
	peerCtx := context.WithValue(ctx, peerNameKey{}, owner.Name)
	out, err := home.LocalDriver("remote").Deliver(peerCtx, types.DeliverRequest{
		DeliveryID: "d-race", EscalationID: "owner-race",
		Envelope: types.Envelope{Project: "default", Question: "Ship?"},
	})
	if err != nil || out.Handle == "" {
		t.Fatalf("deliver = %+v, %v", out, err)
	}
	surface.mu.Lock()
	tok := surface.token
	surface.mu.Unlock()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = home.LocalDriver("remote").Withdraw(peerCtx, types.WithdrawRequest{Handle: out.Handle, Reason: "done"})
	}()
	go func() {
		defer wg.Done()
		_, _ = home.Resolve(ctx, relay, "owner-race", tok, types.PendingAnswer{Choice: "approve"})
	}()
	wg.Wait()

	// After withdrawal completes, Resolve must reject the cleared token.
	if _, err := home.Resolve(ctx, relay, "owner-race", tok, types.PendingAnswer{Choice: "approve"}); !errors.Is(err, store.ErrInvalidToken) {
		t.Fatalf("Resolve after Withdraw = %v, want ErrInvalidToken", err)
	}
}

func TestAnswerRelayForwardClearsRetryWhenAlreadyForwarded(t *testing.T) {
	owner, home := makeNode(t, "owner"), makeNode(t, "home")
	owner.Address = closedAddress(t)
	pins := makePins(t, owner.Node, home.Node)
	client := makeClient(t, home, pins, owner.Node)
	clock := fakeClock()
	db := openStore(t, home.Name, clock)
	relay := NewAnswerRelay(client, db, nil, clock)

	ans := types.PendingAnswer{
		DeliveryID: "d-fwd", OwnerNode: owner.Name, EscalationID: "e-fwd",
		Choice: "approve", RecordedAt: clock.Now(),
	}
	if err := db.AddPendingAnswer(t.Context(), ans); err != nil {
		t.Fatal(err)
	}
	relay.retries[ans.DeliveryID] = retryState{next: clock.Now().Add(time.Minute), delay: time.Minute, message: "queued"}
	if err := db.MarkAnswerForwarded(t.Context(), ans.DeliveryID); err != nil {
		t.Fatal(err)
	}
	msg, err := relay.forward(t.Context(), ans.DeliveryID)
	if err != nil || msg != "recorded" {
		t.Fatalf("forward(already forwarded) = %q, %v", msg, err)
	}
	if _, exists := relay.retries[ans.DeliveryID]; exists {
		t.Fatalf("stale retry entry was not removed: %+v", relay.retries[ans.DeliveryID])
	}
}

func TestNewPinsRejectsMalformedRetiredPublicKey(t *testing.T) {
	active := makeNode(t, "active")
	if _, err := NewPins([]config.Node{active.Node, {Name: "old", Retired: true}}); err != nil {
		t.Fatalf("retired node without key failed: %v", err)
	}
	if _, err := NewPins([]config.Node{active.Node, {Name: "old", Retired: true, PublicKey: "not-a-key"}}); err == nil {
		t.Fatal("retired node with malformed key was silently accepted")
	}
}
