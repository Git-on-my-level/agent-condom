package cli_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Git-on-my-level/agent-condom/internal/cli"
)

func TestHomeResolutionOrder(t *testing.T) {
	user, cwd, xdg, explicit := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", user)
	t.Chdir(cwd)

	t.Setenv("ACDM_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	if got, want := cli.Home(), filepath.Join(user, ".config", "acdm"); got != want {
		t.Fatalf("default home = %q, want %q", got, want)
	}
	t.Setenv("XDG_CONFIG_HOME", xdg)
	if got, want := cli.Home(), filepath.Join(xdg, "acdm"); got != want {
		t.Fatalf("XDG home = %q, want %q", got, want)
	}
	if err := os.WriteFile(filepath.Join(cwd, "node.toml"), []byte("name = \"n\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := cli.Home(); got != "." {
		t.Fatalf("home with ./node.toml = %q, want \".\"", got)
	}
	t.Setenv("ACDM_HOME", explicit)
	if got := cli.Home(); got != explicit {
		t.Fatalf("ACDM_HOME home = %q, want %q", got, explicit)
	}
}
