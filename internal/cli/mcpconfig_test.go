package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testBinary = "/opt/acdm bin/acdm"

// stubBinary points acdmBinary at a fixed path for the test's duration.
func stubBinary(t *testing.T, path string) {
	t.Helper()
	oldExec, oldEval := executablePath, evalSymlinks
	executablePath = func() (string, error) { return path, nil }
	evalSymlinks = func(p string) (string, error) { return p, nil }
	t.Cleanup(func() { executablePath, evalSymlinks = oldExec, oldEval })
}

func runMCPConfig(t *testing.T, args ...string) (int, string, error) {
	t.Helper()
	var out bytes.Buffer
	c := command{Deps: Deps{Out: &out, Err: &bytes.Buffer{}}}
	code, err := c.mcpConfig(args)
	return code, out.String(), err
}

func TestMCPConfigClaudeCode(t *testing.T) {
	stubBinary(t, testBinary)
	t.Setenv("ACDM_HOME", "")
	_, out, err := runMCPConfig(t, "--client", "claude-code")
	if err != nil {
		t.Fatal(err)
	}
	want := "claude mcp add --scope user acdm -- '/opt/acdm bin/acdm' mcp\n"
	if out != want {
		t.Fatalf("out = %q, want %q", out, want)
	}
}

func TestMCPConfigCodexWithHome(t *testing.T) {
	stubBinary(t, "/usr/local/bin/acdm")
	home := t.TempDir()
	t.Setenv("ACDM_HOME", home)
	_, out, err := runMCPConfig(t, "--client", "codex")
	if err != nil {
		t.Fatal(err)
	}
	want := "codex mcp add acdm --env ACDM_HOME=" + home + " -- /usr/local/bin/acdm mcp\n"
	if out != want {
		t.Fatalf("out = %q, want %q", out, want)
	}
}

func TestMCPConfigClaudeCodeWithHomeQuotesPaths(t *testing.T) {
	stubBinary(t, testBinary)
	home := filepath.Join(t.TempDir(), "acdm home")
	t.Setenv("ACDM_HOME", home)
	_, out, err := runMCPConfig(t, "--client=claude-code")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "-e 'ACDM_HOME="+home+"' acdm -- '/opt/acdm bin/acdm' mcp") {
		t.Fatalf("out = %q", out)
	}
}

func TestMCPConfigAmp(t *testing.T) {
	stubBinary(t, testBinary)
	for _, home := range []string{"", filepath.Join(t.TempDir(), "acdm's home")} {
		t.Run(home, func(t *testing.T) {
			t.Setenv("ACDM_HOME", home)
			code, out, err := runMCPConfig(t, "--client", "amp")
			if err != nil || code != 0 {
				t.Fatalf("code %d, err %v", code, err)
			}
			want := "amp mcp add acdm"
			if home != "" {
				want += " --env 'ACDM_HOME=" + strings.ReplaceAll(home, "'", `'\''`) + "'"
			}
			want += " -- '/opt/acdm bin/acdm' mcp\n"
			if out != want {
				t.Fatalf("out = %q, want %q", out, want)
			}
		})
	}
}

func jsonAfter(t *testing.T, out, heading string) map[string]any {
	t.Helper()
	body, ok := strings.CutPrefix(out, heading+"\n")
	if !ok {
		t.Fatalf("output does not start with %q: %q", heading, out)
	}
	var value map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(body)), &value); err != nil {
		t.Fatalf("invalid JSON %q: %v", body, err)
	}
	return value
}

func TestMCPConfigCursorAndGemini(t *testing.T) {
	stubBinary(t, testBinary)
	t.Setenv("ACDM_HOME", "")
	for client, heading := range map[string]string{
		"cursor": "Add to ~/.cursor/mcp.json:",
		"gemini": "Add to ~/.gemini/settings.json:",
	} {
		_, out, err := runMCPConfig(t, "--client", client)
		if err != nil {
			t.Fatal(err)
		}
		value := jsonAfter(t, out, heading)
		server := value["mcpServers"].(map[string]any)["acdm"].(map[string]any)
		if server["command"] != testBinary || len(server["args"].([]any)) != 1 || server["args"].([]any)[0] != "mcp" {
			t.Fatalf("%s server = %v", client, server)
		}
		if _, ok := server["env"]; ok {
			t.Fatalf("%s: env present without ACDM_HOME: %v", client, server)
		}
	}
}

func TestMCPConfigOpencode(t *testing.T) {
	stubBinary(t, testBinary)
	home := t.TempDir()
	t.Setenv("ACDM_HOME", home)
	_, out, err := runMCPConfig(t, "--client", "opencode")
	if err != nil {
		t.Fatal(err)
	}
	value := jsonAfter(t, out, "Add to opencode.json (or ~/.config/opencode/opencode.json):")
	if value["$schema"] != "https://opencode.ai/config.json" {
		t.Fatalf("schema = %v", value["$schema"])
	}
	server := value["mcp"].(map[string]any)["acdm"].(map[string]any)
	command := server["command"].([]any)
	if server["type"] != "local" || server["enabled"] != true || command[0] != testBinary || command[1] != "mcp" {
		t.Fatalf("server = %v", server)
	}
	env := server["environment"].(map[string]any)
	if env["ACDM_HOME"] != home {
		t.Fatalf("environment = %v", env)
	}
}

func TestMCPConfigGenericJSONWithHome(t *testing.T) {
	stubBinary(t, testBinary)
	home := t.TempDir()
	t.Setenv("ACDM_HOME", home)
	_, out, err := runMCPConfig(t, "--client", "json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Generic MCP server entry for any MCP client") {
		t.Fatalf("heading missing: %q", out)
	}
	body := out[strings.Index(out, "\n")+1:]
	var value struct {
		MCPServers map[string]struct {
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(body), &value); err != nil {
		t.Fatal(err)
	}
	server := value.MCPServers["acdm"]
	if server.Command != testBinary || strings.Join(server.Args, " ") != "mcp" || server.Env["ACDM_HOME"] != home {
		t.Fatalf("server = %+v", server)
	}
}

func TestMCPConfigPrintsAllClients(t *testing.T) {
	stubBinary(t, testBinary)
	t.Setenv("ACDM_HOME", "")
	code, out, err := runMCPConfig(t)
	if err != nil || code != 0 {
		t.Fatalf("code %d, err %v", code, err)
	}
	for _, name := range mcpClientNames {
		if !strings.Contains(out, "# "+name+"\n") {
			t.Fatalf("missing heading for %s in %q", name, out)
		}
	}
}

func TestMCPConfigUnknownClient(t *testing.T) {
	stubBinary(t, testBinary)
	code, _, err := runMCPConfig(t, "--client", "vim")
	if code != 2 || err == nil {
		t.Fatalf("code %d, err %v", code, err)
	}
	for _, name := range mcpClientNames {
		if !strings.Contains(err.Error(), name) {
			t.Fatalf("error %q does not list %s", err, name)
		}
	}
}

func TestAcdmBinaryResolvesSymlinks(t *testing.T) {
	oldExec, oldEval := executablePath, evalSymlinks
	t.Cleanup(func() { executablePath, evalSymlinks = oldExec, oldEval })
	dir := t.TempDir()
	target := filepath.Join(dir, "real-acdm")
	if err := os.WriteFile(target, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	executablePath = func() (string, error) { return "link-acdm", nil }
	evalSymlinks = func(p string) (string, error) {
		if p != "link-acdm" {
			return "", errors.New("unexpected path")
		}
		return target, nil
	}
	got, err := acdmBinary()
	if err != nil || got != target {
		t.Fatalf("acdmBinary = %q, %v", got, err)
	}
}
