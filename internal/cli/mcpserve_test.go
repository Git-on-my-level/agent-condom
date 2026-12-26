package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/Git-on-my-level/agent-condom/internal/cli"
)

func TestMCPServeRejectsUnsafeConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name, token, origin, listen, want string
		mode                              os.FileMode
	}{
		{"public token file", strings.Repeat("a", 48), "https://acdm.example.com", "127.0.0.1:0", "private regular file", 0644},
		{"short token", "short", "https://acdm.example.com", "127.0.0.1:0", "at least 32", 0600},
		{"plaintext origin", strings.Repeat("a", 48), "http://acdm.example.com", "127.0.0.1:0", "HTTPS origin", 0600},
		{"public listener", strings.Repeat("a", 48), "https://acdm.example.com", "0.0.0.0:7466", "127.0.0.1", 0600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "worker-token")
			if err := os.WriteFile(path, []byte(tc.token), tc.mode); err != nil {
				t.Fatal(err)
			}
			code, _, stderr := run(t, []string{"mcp", "serve", "--origin", tc.origin, "--token-file", path, "--listen", tc.listen}, "", cli.Deps{Client: &fakeClient{}})
			if code == 0 || !strings.Contains(stderr, tc.want) {
				t.Fatalf("mcp serve = %d, %q", code, stderr)
			}
			if strings.Contains(stderr, tc.token) {
				t.Fatal("token leaked to stderr")
			}
		})
	}
	for _, args := range [][]string{{"mcp", "serve"}, {"mcp", "serve", "--origin", "https://acdm.example.com"}} {
		code, _, stderr := run(t, args, "", cli.Deps{})
		if code != 2 || !strings.Contains(stderr, "required") {
			t.Fatalf("mcp serve = %d, %q", code, stderr)
		}
	}
}

func TestMCPServeRejectsFIFOTokenWithoutBlocking(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "token.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo unsupported: %v", err)
	}
	code, _, stderr := run(t, []string{
		"mcp", "serve", "--origin", "https://acdm.example.com", "--token-file", fifo, "--listen", "127.0.0.1:0",
	}, "", cli.Deps{Client: &fakeClient{}})
	if code == 0 || !strings.Contains(stderr, "private regular file") {
		t.Fatalf("mcp serve on FIFO = %d, %q", code, stderr)
	}
}

func TestMCPServeRejectsInvalidListenPortWithUsageExitCode(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	for _, listen := range []string{"127.0.0.1:notaport", "127.0.0.1:99999"} {
		code, _, stderr := run(t, []string{
			"mcp", "serve", "--origin", "https://acdm.example.com", "--token-file", missing, "--listen", listen,
		}, "", cli.Deps{Client: &fakeClient{}})
		if code != 2 || !strings.Contains(stderr, "--listen must be 127.0.0.1:PORT") {
			t.Fatalf("mcp serve --listen %s = %d, %q; want exit 2", listen, code, stderr)
		}
	}
}
