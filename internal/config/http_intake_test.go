package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Git-on-my-level/agent-condom/internal/config"
)

func TestHTTPIntakeValidation(t *testing.T) {
	const base = `
[alerts]
chain = ["inbox"]
[channel.inbox]
driver = "inbox"
home = "*"
[http_intake]
`
	for _, tc := range []struct{ name, body, want string }{
		{"disabled", `enabled = false`, ""},
		{"env", "enabled = true\nlisten = \"127.0.0.1:8787\"\ntoken_env = \"T\"", ""},
		{"file", "enabled = true\nlisten = \":8787\"\ntoken_file = \"/t\"", ""},
		{"no token", "enabled = true\nlisten = \"127.0.0.1:8787\"", "unauthenticated"},
		{"blank token", "enabled = true\nlisten = \"127.0.0.1:8787\"\ntoken_env = \" \"", "unauthenticated"},
		{"both tokens", "enabled = true\nlisten = \"127.0.0.1:8787\"\ntoken_env = \"T\"\ntoken_file = \"/t\"", "not both"},
		{"no listen", "enabled = true\ntoken_env = \"T\"", "http_intake.listen"},
		{"no port", "enabled = true\nlisten = \"127.0.0.1\"\ntoken_env = \"T\"", "HOST:PORT"},
		{"bad port", "enabled = true\nlisten = \"127.0.0.1:x\"\ntoken_env = \"T\"", "invalid port"},
		{"negative body", "max_body_bytes = -1", "max_body_bytes"},
	} {
		cfg, err := config.LoadConfig(writeTOML(t, base+tc.body))
		if err != nil {
			t.Fatal(tc.name, err)
		}
		err = config.Validate(cfg, "node-a")
		if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
		if tc.name == "env" && cfg.HTTPIntake.MaxBodyBytes != 256*1024 {
			t.Errorf("default max_body_bytes = %d", cfg.HTTPIntake.MaxBodyBytes)
		}
	}
}

func TestHTTPIntakeToken(t *testing.T) {
	t.Setenv("INTAKE_TEST", " from-env\n")
	if got, err := (config.HTTPIntakeConfig{TokenEnv: "INTAKE_TEST"}).Token(); err != nil || got != "from-env" {
		t.Fatal(got, err)
	}
	if _, err := (config.HTTPIntakeConfig{TokenEnv: "INTAKE_TEST_UNSET"}).Token(); err == nil {
		t.Fatal("accepted an unset variable")
	}
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("from-file\n"), 0600); err != nil {
		t.Fatal(err)
	}
	intake := config.HTTPIntakeConfig{TokenFile: path}
	if got, err := intake.Token(); err != nil || got != "from-file" {
		t.Fatal(got, err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := intake.Token(); err == nil || strings.Contains(err.Error(), "from-file") {
		t.Fatalf("world-readable token file: %v", err)
	}
}

func TestHTTPIntakeDoesNotChangeFleetHash(t *testing.T) {
	a, _ := config.ConfigHash(&config.Config{})
	b, _ := config.ConfigHash(&config.Config{HTTPIntake: config.HTTPIntakeConfig{Enabled: true, Listen: ":1"}})
	if a != b {
		t.Fatal("a per-node listener would raise a config skew alert")
	}
}
