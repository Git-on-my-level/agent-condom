package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Injectable for tests: the running acdm binary and symlink resolution.
var (
	executablePath = os.Executable
	evalSymlinks   = filepath.EvalSymlinks
)

// acdmBinary returns the absolute path of the running acdm binary with
// symlinks resolved, so MCP clients and service units launch the same build.
func acdmBinary() (string, error) {
	exe, err := executablePath()
	if err != nil {
		return "", fmt.Errorf("locate acdm binary: %w", err)
	}
	resolved, err := evalSymlinks(exe)
	if err != nil {
		return "", fmt.Errorf("resolve acdm binary: %w", err)
	}
	return filepath.Abs(resolved)
}

// mcpSetup is what every client snippet needs to launch `acdm mcp`.
type mcpSetup struct {
	Binary string
	// Home is the absolute ACDM_HOME override, empty when unset.
	Home string
}

// mcpClientNames lists the --client values in the order "print all" uses.
var mcpClientNames = []string{"claude-code", "codex", "amp", "cursor", "opencode", "gemini", "json"}

type stdioServer struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env,omitempty"`
}

type mcpServersFile struct {
	MCPServers map[string]stdioServer `json:"mcpServers"`
}

type opencodeServer struct {
	Type        string            `json:"type"`
	Command     []string          `json:"command"`
	Environment map[string]string `json:"environment,omitempty"`
	Enabled     bool              `json:"enabled"`
}

type opencodeFile struct {
	Schema string                    `json:"$schema"`
	MCP    map[string]opencodeServer `json:"mcp"`
}

func (s mcpSetup) env() map[string]string {
	if s.Home == "" {
		return nil
	}
	return map[string]string{"ACDM_HOME": s.Home}
}

func (s mcpSetup) mcpServers() mcpServersFile {
	return mcpServersFile{MCPServers: map[string]stdioServer{
		"acdm": {Command: s.Binary, Args: []string{"mcp"}, Env: s.env()},
	}}
}

// renderMCPClient returns the instruction text for one client, pretty-printed
// JSON where the client expects a config file.
func renderMCPClient(client string, s mcpSetup) (string, error) {
	switch client {
	case "claude-code":
		argv := []string{"claude", "mcp", "add", "--scope", "user"}
		if s.Home != "" {
			argv = append(argv, "-e", "ACDM_HOME="+s.Home)
		}
		argv = append(argv, "acdm", "--", s.Binary, "mcp")
		return shellJoin(argv), nil
	case "codex", "amp":
		argv := []string{client, "mcp", "add", "acdm"}
		if s.Home != "" {
			argv = append(argv, "--env", "ACDM_HOME="+s.Home)
		}
		argv = append(argv, "--", s.Binary, "mcp")
		return shellJoin(argv), nil
	case "cursor":
		return jsonBlock("Add to ~/.cursor/mcp.json:", s.mcpServers())
	case "gemini":
		return jsonBlock("Add to ~/.gemini/settings.json:", s.mcpServers())
	case "opencode":
		return jsonBlock("Add to opencode.json (or ~/.config/opencode/opencode.json):", opencodeFile{
			Schema: "https://opencode.ai/config.json",
			MCP: map[string]opencodeServer{"acdm": {
				Type:        "local",
				Command:     []string{s.Binary, "mcp"},
				Environment: s.env(),
				Enabled:     true,
			}},
		})
	case "json":
		return jsonBlock("Generic MCP server entry for any MCP client (Hermes, OpenClaw, Claude Desktop, …):", s.mcpServers())
	}
	return "", fmt.Errorf("unknown client %q: use one of %s", client, strings.Join(mcpClientNames, ", "))
}

func jsonBlock(heading string, value any) (string, error) {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return "", err
	}
	return heading + "\n" + string(data), nil
}

var plainShellWord = regexp.MustCompile(`^[A-Za-z0-9_./:=@%+,-]+$`)

// shellJoin renders argv as a copy-pasteable shell command.
func shellJoin(argv []string) string {
	words := make([]string, len(argv))
	for i, arg := range argv {
		if plainShellWord.MatchString(arg) {
			words[i] = arg
			continue
		}
		words[i] = "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
	}
	return strings.Join(words, " ")
}

// mcpConfig implements `acdm mcp config [--client NAME]`.
func (c *command) mcpConfig(args []string) (int, error) {
	flags := c.flags("mcp config")
	client := flags.String("client", "", "one of "+strings.Join(mcpClientNames, ", ")+" (default: all)")
	if err := c.parse(flags, args, 0, 0); err != nil {
		return 2, err
	}
	binary, err := acdmBinary()
	if err != nil {
		return 1, err
	}
	setup := mcpSetup{Binary: binary}
	// Embed the effective config home only when it is not the default, so the
	// MCP server finds the same node.toml from any working directory.
	if home := Home(); os.Getenv("ACDM_HOME") != "" || home == "." {
		abs, err := filepath.Abs(home)
		if err != nil {
			return 1, err
		}
		setup.Home = abs
	}

	names := mcpClientNames
	if *client != "" {
		names = []string{*client}
	}
	snippets := make(map[string]string, len(names))
	for _, name := range names {
		if snippets[name], err = renderMCPClient(name, setup); err != nil {
			return 2, err
		}
	}
	if c.format == "json" {
		return 0, c.json(snippets)
	}
	if *client != "" {
		_, err := fmt.Fprintln(c.Out, snippets[*client])
		return 0, err
	}
	for i, name := range names {
		if i > 0 {
			fmt.Fprintln(c.Out)
		}
		if _, err := fmt.Fprintf(c.Out, "# %s\n%s\n", name, snippets[name]); err != nil {
			return 1, err
		}
	}
	return 0, nil
}
