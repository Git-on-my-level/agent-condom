package cli

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Git-on-my-level/agent-condom/internal/config"
)

const (
	launchdLabel = "dev.acdm.serve"
	systemdUnit  = "acdm.service"
)

// serviceEnv is everything service management reads from or runs against
// outside this package. Tests replace newServiceEnv so nothing real runs.
type serviceEnv struct {
	Home       string
	GOOS       string
	UID        int
	PATH       string
	Executable func() (string, error)
	Run        func(ctx context.Context, name string, args ...string) ([]byte, error)
}

var newServiceEnv = func() (serviceEnv, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return serviceEnv{}, err
	}
	return serviceEnv{
		Home:       home,
		GOOS:       runtime.GOOS,
		UID:        os.Getuid(),
		PATH:       os.Getenv("PATH"),
		Executable: acdmBinary,
		Run:        runCommand,
	}, nil
}

func runCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

// serviceCmd is one command in a plan. optional commands are expected to fail
// in some states (for example bootout of an agent that is not loaded), so a
// failure is ignored on install.
type serviceCmd struct {
	argv     []string
	optional bool
}

type serviceDir struct {
	path string
	mode fs.FileMode
}

// servicePlan describes what install, uninstall and status do on this OS.
type servicePlan struct {
	unitPath  string
	dirs      []serviceDir
	content   []byte
	install   []serviceCmd
	uninstall []serviceCmd
	// afterRemove runs once the unit file is gone (systemd needs a reload).
	afterRemove []serviceCmd
	status      []string
}

func buildServicePlan(env serviceEnv, nodeDir, dataDir, bin string) (servicePlan, error) {
	switch env.GOOS {
	case "darwin":
		domain := fmt.Sprintf("gui/%d", env.UID)
		target := domain + "/" + launchdLabel
		plist := filepath.Join(env.Home, "Library", "LaunchAgents", launchdLabel+".plist")
		return servicePlan{
			unitPath: plist,
			dirs: []serviceDir{
				{path: filepath.Dir(plist), mode: 0o755},
				{path: dataDir, mode: 0o700},
			},
			content: launchdPlist(bin, nodeDir, env.PATH, filepath.Join(dataDir, "acdm.log")),
			install: []serviceCmd{
				{argv: []string{"launchctl", "bootout", target}, optional: true},
				{argv: []string{"launchctl", "bootstrap", domain, plist}},
			},
			uninstall: []serviceCmd{{argv: []string{"launchctl", "bootout", target}}},
			status:    []string{"launchctl", "print", target},
		}, nil
	case "linux":
		unit := filepath.Join(env.Home, ".config", "systemd", "user", systemdUnit)
		return servicePlan{
			unitPath: unit,
			dirs:     []serviceDir{{path: filepath.Dir(unit), mode: 0o755}},
			content:  systemdUnitText(bin, nodeDir, env.PATH),
			install: []serviceCmd{
				{argv: []string{"systemctl", "--user", "daemon-reload"}},
				{argv: []string{"systemctl", "--user", "enable", "--now", systemdUnit}},
			},
			uninstall:   []serviceCmd{{argv: []string{"systemctl", "--user", "disable", "--now", systemdUnit}}},
			afterRemove: []serviceCmd{{argv: []string{"systemctl", "--user", "daemon-reload"}}},
			status:      []string{"systemctl", "--user", "status", systemdUnit, "--no-pager"},
		}, nil
	}
	return servicePlan{}, fmt.Errorf("acdm service supports macOS (launchd) and Linux (systemd --user), not %s", env.GOOS)
}

// launchdPlist renders a LaunchAgent for `acdm serve`.
func launchdPlist(bin, nodeDir, pathEnv, logPath string) []byte {
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString(`<plist version="1.0">` + "\n<dict>\n")
	plistKey(&b, "Label")
	plistString(&b, launchdLabel)
	plistKey(&b, "ProgramArguments")
	b.WriteString("\t<array>\n")
	plistString(&b, bin)
	plistString(&b, "serve")
	b.WriteString("\t</array>\n")
	plistKey(&b, "EnvironmentVariables")
	b.WriteString("\t<dict>\n")
	plistKey(&b, "ACDM_HOME")
	plistString(&b, nodeDir)
	if pathEnv != "" {
		plistKey(&b, "PATH")
		plistString(&b, pathEnv)
	}
	b.WriteString("\t</dict>\n")
	plistKey(&b, "WorkingDirectory")
	plistString(&b, nodeDir)
	plistKey(&b, "RunAtLoad")
	b.WriteString("\t<true/>\n")
	plistKey(&b, "KeepAlive")
	b.WriteString("\t<true/>\n")
	plistKey(&b, "StandardOutPath")
	plistString(&b, logPath)
	plistKey(&b, "StandardErrorPath")
	plistString(&b, logPath)
	b.WriteString("</dict>\n</plist>\n")
	return b.Bytes()
}

func plistKey(b *bytes.Buffer, key string) {
	b.WriteString("\t<key>")
	xml.EscapeText(b, []byte(key))
	b.WriteString("</key>\n")
}

func plistString(b *bytes.Buffer, value string) {
	b.WriteString("\t<string>")
	xml.EscapeText(b, []byte(value))
	b.WriteString("</string>\n")
}

// systemdUnitText renders the user unit for `acdm serve`.
func systemdUnitText(bin, nodeDir, pathEnv string) []byte {
	var b strings.Builder
	b.WriteString("[Unit]\nDescription=agent-condom node\n\n[Service]\n")
	fmt.Fprintf(&b, "ExecStart=%s serve\n", systemdWord(bin))
	fmt.Fprintf(&b, "WorkingDirectory=%s\n", systemdWord(nodeDir))
	fmt.Fprintf(&b, "Environment=%s\n", systemdWord("ACDM_HOME="+nodeDir))
	if pathEnv != "" {
		fmt.Fprintf(&b, "Environment=%s\n", systemdWord("PATH="+pathEnv))
	}
	b.WriteString("Restart=on-failure\n\n[Install]\nWantedBy=default.target\n")
	return []byte(b.String())
}

// systemdWord escapes one unit-file value: % is a specifier in systemd, and
// values with whitespace or quotes are wrapped in double quotes.
func systemdWord(value string) string {
	value = strings.ReplaceAll(value, "%", "%%")
	if !strings.ContainsAny(value, " \t'\"\\\n\r") {
		return value
	}
	value = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`).Replace(value)
	return `"` + value + `"`
}

// service implements `acdm service install|uninstall|status [--print]`.
func (c *command) service(ctx context.Context, args []string) (int, error) {
	c.topic = "service"
	action, args, err := c.subcommand(args)
	if err != nil {
		return 2, err
	}
	if _, ok := topicHelp("service " + action); !ok {
		return 2, fmt.Errorf("unknown service action %q: use install, uninstall or status", action)
	}
	flags := c.flags("service " + action)
	printOnly := flags.Bool("print", false, "print the unit and commands without writing or running anything")
	if err := c.parse(flags, args, 0, 0); err != nil {
		return 2, err
	}
	env, err := newServiceEnv()
	if err != nil {
		return 1, err
	}

	var nodeDir, dataDir, bin string
	if action == "install" {
		if _, err := os.Stat(c.NodePath); errors.Is(err, fs.ErrNotExist) {
			return 1, fmt.Errorf("no node config at %s: run acdm init first", c.NodePath)
		} else if err != nil {
			return 1, err
		}
		node, err := config.LoadNode(c.NodePath)
		if err != nil {
			return 1, err
		}
		if nodeDir, err = filepath.Abs(filepath.Dir(c.NodePath)); err != nil {
			return 1, err
		}
		// The service runs with the config home as its working directory, so
		// relative data_dir and corpus_dir resolve the same way they would for
		// `acdm serve` started there.
		dataDir = node.DataDir
		if !filepath.IsAbs(dataDir) {
			dataDir = filepath.Join(nodeDir, dataDir)
		}
		if bin, err = env.Executable(); err != nil {
			return 1, err
		}
	}
	plan, err := buildServicePlan(env, nodeDir, dataDir, bin)
	if err != nil {
		return 1, err
	}

	switch action {
	case "install":
		return c.serviceInstall(ctx, env, plan, *printOnly)
	case "uninstall":
		return c.serviceUninstall(ctx, env, plan, *printOnly)
	default:
		return c.serviceStatus(ctx, env, plan, *printOnly)
	}
}

func (c *command) serviceInstall(ctx context.Context, env serviceEnv, plan servicePlan, printOnly bool) (int, error) {
	if printOnly {
		fmt.Fprintf(c.Out, "# write %s (0644)\n%s\n# then run:\n", plan.unitPath, plan.content)
		for _, cmd := range plan.install {
			fmt.Fprintf(c.Out, "%s\n", shellJoin(cmd.argv))
		}
		return 0, nil
	}
	for _, dir := range plan.dirs {
		if err := os.MkdirAll(dir.path, dir.mode); err != nil {
			return 1, err
		}
	}
	if err := writeAtomicFile(plan.unitPath, plan.content, 0o644); err != nil {
		return 1, err
	}
	for _, cmd := range plan.install {
		if out, err := env.Run(ctx, cmd.argv[0], cmd.argv[1:]...); err != nil && !cmd.optional {
			return 1, failure{error: commandError(cmd.argv, out, err), next: "acdm service status", sent: true}
		}
	}
	return 0, c.confirm(map[string]string{"status": "installed", "unit": plan.unitPath}, "installed "+plan.unitPath)
}

func (c *command) serviceUninstall(ctx context.Context, env serviceEnv, plan servicePlan, printOnly bool) (int, error) {
	if printOnly {
		for _, cmd := range plan.uninstall {
			fmt.Fprintf(c.Out, "%s\n", shellJoin(cmd.argv))
		}
		fmt.Fprintf(c.Out, "# then remove %s\n", plan.unitPath)
		for _, cmd := range plan.afterRemove {
			fmt.Fprintf(c.Out, "%s\n", shellJoin(cmd.argv))
		}
		return 0, nil
	}
	// Stop failures are warnings: a service that is not loaded must still
	// have its file removed.
	for _, cmd := range plan.uninstall {
		if out, err := env.Run(ctx, cmd.argv[0], cmd.argv[1:]...); err != nil {
			c.warn(fmt.Sprintf("%v (continuing)", commandError(cmd.argv, out, err)))
		}
	}
	if err := os.Remove(plan.unitPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return 1, err
	}
	for _, cmd := range plan.afterRemove {
		if out, err := env.Run(ctx, cmd.argv[0], cmd.argv[1:]...); err != nil {
			c.warn(fmt.Sprintf("%v (continuing)", commandError(cmd.argv, out, err)))
		}
	}
	return 0, c.confirm(map[string]string{"status": "removed", "unit": plan.unitPath}, "removed "+plan.unitPath)
}

func (c *command) serviceStatus(ctx context.Context, env serviceEnv, plan servicePlan, printOnly bool) (int, error) {
	if printOnly {
		_, err := fmt.Fprintf(c.Out, "%s\n", shellJoin(plan.status))
		return 0, err
	}
	installed := "not installed"
	if _, err := os.Stat(plan.unitPath); err == nil {
		installed = "installed"
	}
	out, err := env.Run(ctx, plan.status[0], plan.status[1:]...)
	if env.GOOS != "darwin" && len(out) == 0 && err != nil {
		return 1, commandError(plan.status, out, err)
	}
	detail := strings.TrimSpace(string(out))
	text := fmt.Sprintf("%s (%s)\n%s", plan.unitPath, installed, detail)
	if env.GOOS == "darwin" {
		detail = summarizeLaunchd(out, err)
		text = fmt.Sprintf("%s (%s): %s", plan.unitPath, installed, detail)
	}
	return 0, c.confirm(map[string]any{"installed": installed == "installed", "unit": plan.unitPath, "detail": detail}, text)
}

// summarizeLaunchd reduces `launchctl print` output to one line.
func summarizeLaunchd(out []byte, err error) string {
	if err != nil {
		return launchdLabel + ": not loaded"
	}
	var state, pid string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if value, ok := strings.CutPrefix(line, "state = "); ok && state == "" {
			state = value
		}
		if value, ok := strings.CutPrefix(line, "pid = "); ok && pid == "" {
			pid = value
		}
	}
	switch {
	case state == "running" && pid != "":
		return fmt.Sprintf("%s: running (pid %s)", launchdLabel, pid)
	case state != "":
		return fmt.Sprintf("%s: loaded, state %s", launchdLabel, state)
	}
	return launchdLabel + ": loaded"
}

func writeAtomicFile(path string, content []byte, mode fs.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	committed = true
	return nil
}

func commandError(argv []string, out []byte, err error) error {
	text := strings.TrimSpace(string(out))
	if text == "" {
		return fmt.Errorf("%s: %w", strings.Join(argv, " "), err)
	}
	return fmt.Errorf("%s: %w: %s", strings.Join(argv, " "), err, text)
}
