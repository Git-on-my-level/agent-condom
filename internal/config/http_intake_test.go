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
		{"file private", "enabled = true\nlisten = \"10.0.0.5:8787\"\ntoken_file = \"/t\"", ""},
		{"overlay", "enabled = true\nlisten = \"100.64.1.2:8787\"\ntoken_env = \"T\"", ""},
		{"loopback v6", "enabled = true\nlisten = \"[::1]:8787\"\ntoken_env = \"T\"", ""},
		{"scoped link-local v6", "enabled = true\nlisten = \"[fe80::1%eth0]:8787\"\ntoken_env = \"T\"", ""},
		{"ephemeral port", "enabled = true\nlisten = \"127.0.0.1:0\"\ntoken_env = \"T\"", ""},
		{"hostname", "enabled = true\nlisten = \"localhost:8787\"\ntoken_env = \"T\"", ""},
		{"empty host", "enabled = true\nlisten = \":8787\"\ntoken_file = \"/t\"", "unspecified"},
		{"unspecified v4", "enabled = true\nlisten = \"0.0.0.0:8787\"\ntoken_env = \"T\"", "public or unspecified"},
		{"unspecified v6", "enabled = true\nlisten = \"[::]:8787\"\ntoken_env = \"T\"", "public or unspecified"},
		{"public ip", "enabled = true\nlisten = \"198.51.100.10:8787\"\ntoken_env = \"T\"", "public or unspecified"},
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
	const envToken = "from-env-token-0123456789abcdef01"
	const fileToken = "from-file-token-0123456789abcdef0"
	t.Setenv("INTAKE_TEST", " "+envToken+"\n")
	if got, err := (config.HTTPIntakeConfig{TokenEnv: "INTAKE_TEST"}).Token(); err != nil || got != envToken {
		t.Fatal(got, err)
	}
	t.Setenv("INTAKE_SHORT", "short-secret")
	if _, err := (config.HTTPIntakeConfig{TokenEnv: "INTAKE_SHORT"}).Token(); err == nil || !strings.Contains(err.Error(), "32") || strings.Contains(err.Error(), "short-secret") {
		t.Fatalf("short env token: %v", err)
	}
	exact32 := strings.Repeat("x", 32)
	t.Setenv("INTAKE_EXACT32", exact32)
	if got, err := (config.HTTPIntakeConfig{TokenEnv: "INTAKE_EXACT32"}).Token(); err != nil || got != exact32 {
		t.Fatalf("exact 32-byte token = %q, %v", got, err)
	}
	for _, tc := range []struct{ name, val string }{
		{"space", "has space " + strings.Repeat("a", 32)},
		{"vtab", strings.Repeat("a", 16) + "\v" + strings.Repeat("b", 16)},
		{"ff", strings.Repeat("a", 16) + "\f" + strings.Repeat("b", 16)},
		{"nbsp", strings.Repeat("a", 16) + "\u00a0" + strings.Repeat("b", 16)},
	} {
		t.Setenv("INTAKE_WS", tc.val)
		if _, err := (config.HTTPIntakeConfig{TokenEnv: "INTAKE_WS"}).Token(); err == nil || strings.Contains(err.Error(), tc.val) {
			t.Fatalf("%s env token: %v", tc.name, err)
		}
	}
	if _, err := (config.HTTPIntakeConfig{TokenEnv: "INTAKE_TEST_UNSET"}).Token(); err == nil {
		t.Fatal("accepted an unset variable")
	}
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(fileToken+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	intake := config.HTTPIntakeConfig{TokenFile: path}
	if got, err := intake.Token(); err != nil || got != fileToken {
		t.Fatal(got, err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := intake.Token(); err == nil || strings.Contains(err.Error(), fileToken) {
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
