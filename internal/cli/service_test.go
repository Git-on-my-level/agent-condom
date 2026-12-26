package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeRunner struct {
	calls [][]string
	out   []byte
	err   error
}

func (f *fakeRunner) run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, append([]string{name}, args...))
	return f.out, f.err
}

// useFakeService swaps the platform layer for a temp HOME and a recording
// runner, and restores the real one when the test ends.
func useFakeService(t *testing.T, goos string) (*fakeRunner, string) {
	t.Helper()
	home := t.TempDir()
	runner := &fakeRunner{}
	old := newServiceEnv
	newServiceEnv = func() (serviceEnv, error) {
		return serviceEnv{
			Home:       home,
			GOOS:       goos,
			UID:        501,
			PATH:       "/usr/bin:/opt/homebrew/bin",
			Executable: func() (string, error) { return "/opt/acdm/bin/acdm", nil },
			Run:        runner.run,
		}, nil
	}
	t.Cleanup(func() { newServiceEnv = old })
	return runner, home
}

// writeNode creates a minimal node.toml in a fresh ACDM_HOME and returns it.
func writeNode(t *testing.T) (nodePath, dataDir string) {
	t.Helper()
	dir := t.TempDir()
	dataDir = filepath.Join(dir, "data")
	nodePath = filepath.Join(dir, "node.toml")
	body := "name = \"test-node\"\ndata_dir = \"" + dataDir + "\"\n"
	if err := os.WriteFile(nodePath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return nodePath, dataDir
}

func runService(t *testing.T, nodePath string, args ...string) (int, string, error) {
	t.Helper()
	var out bytes.Buffer
	c := command{Deps: Deps{Out: &out, Err: &bytes.Buffer{}, NodePath: nodePath}}
	code, err := c.service(t.Context(), args)
	return code, out.String(), err
}

var errLaunchctl = errors.New("launchctl: not loaded")

func TestServicePrintDarwin(t *testing.T) {
	runner, home := useFakeService(t, "darwin")
	nodePath, dataDir := writeNode(t)
	code, out, err := runService(t, nodePath, "install", "--print")
	if err != nil || code != 0 {
		t.Fatalf("code %d, err %v", code, err)
	}
	plist := filepath.Join(home, "Library", "LaunchAgents", "dev.acdm.serve.plist")
	for _, want := range []string{
		plist,
		"<string>dev.acdm.serve</string>",
		"<string>/opt/acdm/bin/acdm</string>",
		"<string>serve</string>",
		"<key>ACDM_HOME</key>",
		"<key>WorkingDirectory</key>",
		"<string>" + filepath.Dir(nodePath) + "</string>",
		"<key>PATH</key>",
		"<string>/usr/bin:/opt/homebrew/bin</string>",
		"<key>RunAtLoad</key>",
		"<key>KeepAlive</key>",
		"<string>" + filepath.Join(dataDir, "acdm.log") + "</string>",
		"launchctl bootstrap gui/501 " + plist,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("--print missing %q:\n%s", want, out)
		}
	}
	if len(runner.calls) != 0 {
		t.Fatalf("--print ran %v", runner.calls)
	}
	if _, err := os.Stat(filepath.Join(home, "Library")); err == nil {
		t.Fatal("--print wrote files")
	}
	if _, err := os.Stat(dataDir); err == nil {
		t.Fatal("--print created the data dir")
	}
}

func TestServicePrintLinux(t *testing.T) {
	runner, home := useFakeService(t, "linux")
	nodePath, _ := writeNode(t)
	code, out, err := runService(t, nodePath, "install", "--print")
	if err != nil || code != 0 {
		t.Fatalf("code %d, err %v", code, err)
	}
	for _, want := range []string{
		filepath.Join(home, ".config", "systemd", "user", "acdm.service"),
		"Description=agent-condom node",
		"ExecStart=/opt/acdm/bin/acdm serve",
		"Environment=ACDM_HOME=" + filepath.Dir(nodePath),
		"WorkingDirectory=" + filepath.Dir(nodePath),
		"Environment=PATH=/usr/bin:/opt/homebrew/bin",
		"Restart=on-failure",
		"WantedBy=default.target",
		"systemctl --user enable --now acdm.service",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("--print missing %q:\n%s", want, out)
		}
	}
	if len(runner.calls) != 0 {
		t.Fatalf("--print ran %v", runner.calls)
	}
}

func TestServiceInstallDarwinWritesPlistAndBootstraps(t *testing.T) {
	runner, home := useFakeService(t, "darwin")
	nodePath, dataDir := writeNode(t)
	code, _, err := runService(t, nodePath, "install")
	if err != nil || code != 0 {
		t.Fatalf("code %d, err %v", code, err)
	}
	plist := filepath.Join(home, "Library", "LaunchAgents", "dev.acdm.serve.plist")
	info, err := os.Stat(plist)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("plist mode = %v", info.Mode().Perm())
	}
	dataInfo, err := os.Stat(dataDir)
	if err != nil {
		t.Fatalf("data dir not created: %v", err)
	}
	if dataInfo.Mode().Perm() != 0o700 {
		t.Fatalf("data dir mode = %o, want 0700", dataInfo.Mode().Perm())
	}
	entries, err := os.ReadDir(filepath.Dir(plist))
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(plist) {
		t.Fatalf("unexpected files in LaunchAgents after atomic install: %v, %v", entries, err)
	}
	want := [][]string{
		{"launchctl", "bootout", "gui/501/dev.acdm.serve"},
		{"launchctl", "bootstrap", "gui/501", plist},
	}
	if len(runner.calls) != len(want) {
		t.Fatalf("calls = %v", runner.calls)
	}
	for i := range want {
		if strings.Join(runner.calls[i], " ") != strings.Join(want[i], " ") {
			t.Fatalf("call %d = %v, want %v", i, runner.calls[i], want[i])
		}
	}
}

func TestServiceInstallDarwinIgnoresBootoutFailure(t *testing.T) {
	runner, _ := useFakeService(t, "darwin")
	nodePath, _ := writeNode(t)
	runner.err = errLaunchctl
	// bootout fails (not loaded), but bootstrap also fails here, so the
	// install must report the bootstrap error and not the bootout one.
	code, _, err := runService(t, nodePath, "install")
	if code != 1 || err == nil || !strings.Contains(err.Error(), "bootstrap") {
		t.Fatalf("code %d, err %v", code, err)
	}
	if len(runner.calls) != 2 {
		t.Fatalf("calls = %v", runner.calls)
	}
}

func TestServiceInstallLinuxReloadsAndEnables(t *testing.T) {
	runner, home := useFakeService(t, "linux")
	nodePath, _ := writeNode(t)
	code, _, err := runService(t, nodePath, "install")
	if err != nil || code != 0 {
		t.Fatalf("code %d, err %v", code, err)
	}
	unit := filepath.Join(home, ".config", "systemd", "user", "acdm.service")
	data, err := os.ReadFile(unit)
	if err != nil || !strings.Contains(string(data), "ExecStart=/opt/acdm/bin/acdm serve") {
		t.Fatalf("unit = %q, %v", data, err)
	}
	want := []string{
		"systemctl --user daemon-reload",
		"systemctl --user enable --now acdm.service",
	}
	if len(runner.calls) != len(want) {
		t.Fatalf("calls = %v", runner.calls)
	}
	for i := range want {
		if got := strings.Join(runner.calls[i], " "); got != want[i] {
			t.Fatalf("call %d = %q, want %q", i, got, want[i])
		}
	}
}

func TestServiceInstallRequiresNodeConfig(t *testing.T) {
	runner, _ := useFakeService(t, "linux")
	code, _, err := runService(t, filepath.Join(t.TempDir(), "node.toml"), "install")
	if code != 1 || err == nil || !strings.Contains(err.Error(), "acdm init first") {
		t.Fatalf("code %d, err %v", code, err)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("ran %v", runner.calls)
	}
}

func TestServiceUninstallDarwinRemovesPlist(t *testing.T) {
	runner, home := useFakeService(t, "darwin")
	plist := filepath.Join(home, "Library", "LaunchAgents", "dev.acdm.serve.plist")
	if err := os.MkdirAll(filepath.Dir(plist), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plist, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	runner.err = errLaunchctl // not loaded: bootout fails, uninstall still removes the file
	var errOut bytes.Buffer
	c := command{Deps: Deps{Out: &bytes.Buffer{}, Err: &errOut, NodePath: filepath.Join(t.TempDir(), "node.toml")}}
	code, err := c.service(t.Context(), []string{"uninstall"})
	if err != nil || code != 0 {
		t.Fatalf("code %d, err %v", code, err)
	}
	if _, err := os.Stat(plist); err == nil {
		t.Fatal("plist still present")
	}
	if len(runner.calls) != 1 || strings.Join(runner.calls[0], " ") != "launchctl bootout gui/501/dev.acdm.serve" {
		t.Fatalf("calls = %v", runner.calls)
	}
	if !strings.Contains(errOut.String(), "warning") {
		t.Fatalf("expected a warning on stderr, got %q", errOut.String())
	}
}

func TestServiceStatusDarwinSummarizesLaunchctl(t *testing.T) {
	runner, _ := useFakeService(t, "darwin")
	runner.out = []byte("gui/501/dev.acdm.serve = {\n\tstate = running\n\tpid = 4242\n}\n")
	code, out, err := runService(t, filepath.Join(t.TempDir(), "node.toml"), "status", "--text")
	if err != nil || code != 0 {
		t.Fatalf("code %d, err %v", code, err)
	}
	if !strings.Contains(out, "dev.acdm.serve: running (pid 4242)") || !strings.Contains(out, "not installed") {
		t.Fatalf("status = %q", out)
	}
	if got := strings.Join(runner.calls[0], " "); got != "launchctl print gui/501/dev.acdm.serve" {
		t.Fatalf("status ran %q", got)
	}
}

func TestServiceStatusDarwinNotLoaded(t *testing.T) {
	runner, _ := useFakeService(t, "darwin")
	runner.err = errLaunchctl
	_, out, err := runService(t, filepath.Join(t.TempDir(), "node.toml"), "status", "--text")
	if err != nil || !strings.Contains(out, "dev.acdm.serve: not loaded") {
		t.Fatalf("status = %q, %v", out, err)
	}
}

func TestServiceStatusLinuxRunsSystemctl(t *testing.T) {
	runner, _ := useFakeService(t, "linux")
	runner.out = []byte("acdm.service - agent-condom node\n")
	_, out, err := runService(t, filepath.Join(t.TempDir(), "node.toml"), "status", "--text")
	if err != nil || !strings.Contains(out, "agent-condom node") {
		t.Fatalf("status = %q, %v", out, err)
	}
	want := "systemctl --user status acdm.service --no-pager"
	if got := strings.Join(runner.calls[0], " "); got != want {
		t.Fatalf("status ran %q", got)
	}
}

func TestServiceRejectsUnknownAction(t *testing.T) {
	useFakeService(t, "linux")
	code, _, err := runService(t, "", "restart")
	if code != 2 || err == nil {
		t.Fatalf("code %d, err %v", code, err)
	}
}

func TestSystemdWordEscapes(t *testing.T) {
	if got := systemdWord("/plain/path"); got != "/plain/path" {
		t.Fatalf("plain = %q", got)
	}
	if got := systemdWord("/a b/100%"); got != `"/a b/100%%"` {
		t.Fatalf("spaced = %q", got)
	}
}

func TestSystemdUnitEscapesSingleQuotesAndNewlines(t *testing.T) {
	quotedDir := "/tmp/node's dir"
	out := string(systemdUnitText("/opt/acdm/bin/acdm", quotedDir, "/usr/bin:/opt/it's/bin\nExecStart=/bin/evil\r"))
	if !strings.Contains(out, `WorkingDirectory="`+quotedDir+`"`) {
		t.Fatalf("single-quoted WorkingDirectory was not double-quoted:\n%s", out)
	}
	if strings.Contains(out, "\nExecStart=/bin/evil") {
		t.Fatalf("newline in PATH injected a systemd directive:\n%s", out)
	}
	if !strings.Contains(out, `Environment="PATH=/usr/bin:/opt/it's/bin\nExecStart=/bin/evil\r"`) {
		t.Fatalf("PATH was not quoted and escaped:\n%s", out)
	}
}
