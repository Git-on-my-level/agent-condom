package app_test

import (
	"context"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/api"
	"github.com/Git-on-my-level/agent-condom/internal/app"
	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func freeAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().String()
}

func TestServeHTTPIntake(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	intake := freeAddress(t)
	write(t, path, fmt.Sprintf(`
[http_intake]
enabled = true
listen = %q
token_env = "INTAKE_SERVE_TEST"
[alerts]
chain = ["inbox"]
[channel.inbox]
driver = "inbox"
home = "*"
[project.default]
mode = "live"
[[project.default.route]]
judge = false
chain = ["inbox"]
`, intake))
	cfg, err := config.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	node := &config.NodeConfig{Name: "sample", DataDir: filepath.Join(dir, "data"), ListenLocal: freeAddress(t), IdentityDir: dir}
	runtime := app.Runtime{TickInterval: 15 * time.Millisecond, Version: "v-test"}

	t.Setenv("INTAKE_SERVE_TEST", "")
	if err := runtime.Serve(t.Context(), node, cfg); err == nil || !strings.Contains(err.Error(), "no bearer token") {
		t.Fatalf("served without a token: %v", err)
	}

	const serveToken = "serve-secret-token-0123456789abcdef"
	t.Setenv("INTAKE_SERVE_TEST", serveToken)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runtime.Serve(ctx, node, cfg) }()

	remote, err := api.NewIntakeClient("http://"+intake, serveToken)
	if err != nil {
		t.Fatal(err)
	}
	env := envelope("remote-1", "Which ships?")
	env.Items = []types.ChecklistItem{{ID: "a", Label: "One"}, {ID: "b", Label: "Two"}}
	var id string
	eventually(t, func() bool {
		got, _, err := remote.Submit(ctx, env)
		id = got.ID
		return err == nil
	})
	eventually(t, func() bool {
		got, err := remote.Get(ctx, id, 0)
		return err == nil && got.State == types.StateDelivered && len(got.Envelope.Items) == 2
	})
	local, err := api.NewClient(node.ListenLocal)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := local.Get(ctx, id, 0); err != nil || got.ID != id {
		t.Fatalf("local API does not see the remote ask: %+v, %v", got, err)
	}
	env = envelope("relative", "Look?")
	env.Attachments = []types.Attachment{{Path: "shot.png"}}
	if _, _, err := local.Submit(ctx, env); err == nil || !strings.Contains(err.Error(), "must be absolute") {
		t.Fatalf("relative attachment path: %v", err)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("shutdown: %v", err)
		}
	case <-time.After(7 * time.Second):
		t.Fatal("serve did not shut down")
	}
	if conn, err := net.DialTimeout("tcp", intake, time.Second); err == nil {
		conn.Close()
		t.Fatal("intake still listens after shutdown")
	}
}
