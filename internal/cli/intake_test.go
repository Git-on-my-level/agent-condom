package cli_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Git-on-my-level/agent-condom/internal/cli"
)

func TestAskUsesIntakeWhenTokenIsSet(t *testing.T) {
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "n-1", "state": "closed", "closed": map[string]any{"state": "resolved", "text": "Yes"}})
	}))
	defer server.Close()
	file := filepath.Join(t.TempDir(), "ask.json")
	if err := os.WriteFile(file, []byte(envelope), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ACDM_TOKEN", "")
	t.Setenv("OTHER_TOKEN", "other-secret")
	t.Setenv("ACDM_URL", "")

	ask := func(want string, args ...string) {
		t.Helper()
		seen = nil
		code, out, stderr := run(t, args, envelope, cli.Deps{})
		if code != 0 || !strings.Contains(out, `"text":"Yes"`) || len(seen) != 1 || seen[0] != want {
			t.Fatalf("%v = %d, %s%s, requests %q, want %q", args, code, out, stderr, seen, want)
		}
	}
	// Without a token the URL is the node API, as before.
	ask("POST /v1/escalations ", "ask", "--file", file, "--url", server.URL)
	ask("POST /v1/ask Bearer other-secret", "ask", "--file", "-", "--url", server.URL, "--token-env", "OTHER_TOKEN")
	t.Setenv("ACDM_URL", server.URL)
	t.Setenv("ACDM_TOKEN", "default-secret")
	ask("POST /v1/ask Bearer default-secret", "ask", "--file", file)
	ask("GET /v1/ask/n-1 Bearer default-secret", "await", "n-1")

	code, _, stderr := run(t, []string{"ask", "--file", file, "--url", server.URL, "--token-env", "UNSET_TOKEN"}, "", cli.Deps{})
	if code != 2 || !strings.Contains(stderr, "no intake token in $UNSET_TOKEN") {
		t.Fatalf("unset token = %d %s", code, stderr)
	}
	code, _, stderr = run(t, []string{"ask", "--file", file, "--url", "http://203.0.113.9:8787"}, "", cli.Deps{})
	if code != 2 || !strings.Contains(stderr, "plain http") || strings.Contains(stderr, "default-secret") {
		t.Fatalf("public http = %d %s", code, stderr)
	}
}
