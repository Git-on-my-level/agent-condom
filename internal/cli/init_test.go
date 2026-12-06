package cli_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Git-on-my-level/agent-condom/internal/cli"
	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/peer"
)

func TestInitGeneratesIdentityAndConfigs(t *testing.T) {
	dir := t.TempDir()
	args := []string{"init", "--dir", dir, "--name", "node-a"}
	code, _, stderr := run(t, args, "", cli.Deps{})
	if code != 0 {
		t.Fatalf("init = %d, %s", code, stderr)
	}
	node, err := config.LoadNode(filepath.Join(dir, "node.toml"))
	if err != nil || node.Name != "node-a" || node.ListenLocal != config.DefaultListenLocal || node.ListenPeer != "" {
		t.Fatalf("node config = %+v, %v", node, err)
	}
	cfg, err := config.LoadConfig(filepath.Join(dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := config.Validate(cfg, node.Name); err != nil {
		t.Fatal(err)
	}
	certPath := filepath.Join(dir, "node.crt")
	keyPath := filepath.Join(dir, "node.key")
	identity, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	key, ok := identity.PrivateKey.(ed25519.PrivateKey)
	if !ok {
		t.Fatalf("key is %T", identity.PrivateKey)
	}
	cert := identity.Leaf
	if cert == nil || cert.Subject.CommonName != node.Name || cert.SignatureAlgorithm != x509.PureEd25519 {
		t.Fatalf("unexpected certificate: %+v", cert)
	}
	public := key.Public().(ed25519.PublicKey)
	if len(cfg.Nodes) != 1 || cfg.Nodes[0].Name != node.Name || cfg.Nodes[0].PublicKey != peer.EncodePublicKey(public) {
		t.Fatalf("starter config did not pin the generated identity: %+v", cfg.Nodes)
	}
	if err := cert.CheckSignature(cert.SignatureAlgorithm, cert.RawTBSCertificate, cert.Signature); err != nil {
		t.Fatalf("certificate is not self-signed: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	for _, usage := range []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth} {
		if _, err := cert.Verify(x509.VerifyOptions{Roots: pool, DNSName: node.Name, KeyUsages: []x509.ExtKeyUsage{usage}}); err != nil {
			t.Fatalf("certificate rejected for usage %v: %v", usage, err)
		}
	}
	permissions, err := os.Stat(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && permissions.Mode().Perm()&0077 != 0 {
		t.Fatalf("private key mode = %o", permissions.Mode().Perm())
	}
	original, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if code, _, _ := run(t, args, "", cli.Deps{}); code == 0 {
		t.Fatal("reinitialization unexpectedly succeeded")
	}
	got, err := os.ReadFile(keyPath)
	if err != nil || !bytes.Equal(got, original) {
		t.Fatalf("reinitialization changed the private key: %v", err)
	}
}

func TestInitRollsBackOnExistingConfig(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "config.toml", "existing config")
	if code, _, _ := run(t, []string{"init", "--dir", dir}, "", cli.Deps{}); code == 0 {
		t.Fatal("init unexpectedly replaced a config")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "existing config" {
		t.Fatalf("existing config changed: %q, %v", data, err)
	}
	for _, name := range []string{"node.toml", "node.key", "node.crt"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s left after init failure: %v", name, err)
		}
	}
}

// fakeJudgePath puts a stub judge CLI named name on a fresh PATH and returns
// its absolute path. PATH is restored after the test.
func fakeJudgePath(t *testing.T, names ...string) (string, string) {
	t.Helper()
	bin := t.TempDir()
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	return bin, filepath.Join(bin, names[0])
}

// enableJudge uncomments the [[judge.chain]] block containing marker the way
// the next-steps instructions tell a user to: drop the leading "# " per line.
func enableJudge(t *testing.T, text, marker string) string {
	t.Helper()
	blocks := strings.Split(text, "\n\n")
	found := false
	for i, block := range blocks {
		if !strings.Contains(block, "[[judge.chain]]") || !strings.Contains(block, marker) {
			continue
		}
		lines := strings.Split(block, "\n")
		for j, line := range lines {
			lines[j] = strings.TrimPrefix(line, "# ")
		}
		blocks[i] = strings.Join(lines, "\n")
		found = true
	}
	if !found {
		t.Fatalf("no judge block contains %q", marker)
	}
	return strings.Join(blocks, "\n\n")
}

func TestInitStarterConfigOffersDetectedJudges(t *testing.T) {
	_, claude := fakeJudgePath(t, "claude")
	dir := t.TempDir()
	code, out, stderr := run(t, []string{"init", "--dir", dir}, "", cli.Deps{})
	if code != 0 {
		t.Fatalf("init = %d, %s", code, stderr)
	}
	configPath := filepath.Join(dir, "config.toml")
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{
		"# [[judge.chain]]   # detected: " + claude,
		`driver = "inbox"`,
		`home = "*"`,
		"max_open = 5",
		`chain = ["inbox"]`,
		`extends = "builtin:minimal"`,
		`mode = "shadow"`,
		`final = "escalate"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("starter config missing %q:\n%s", want, text)
		}
	}
	if n := strings.Count(text, "# [[judge.chain]]   # not found on PATH"); n != 2 {
		t.Errorf("not-found judges = %d, want 2 (codex, ollama)", n)
	}
	if strings.Contains(text, "\n[[judge.chain]]") {
		t.Errorf("starter config must not activate a judge chain:\n%s", text)
	}
	for _, want := range []string{
		"Next steps:",
		"1. Pick a judge: uncomment one [[judge.chain]] block in " + configPath + " (detected: claude).",
		"5. Stay in shadow",
		"Full guide: https://github.com/Git-on-my-level/agent-condom/blob/main/docs/onboarding.md\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("next steps missing %q:\n%s", want, out)
		}
	}

	// The generated files must load and validate, and the uncommented judge
	// block must produce the contract argv and timeout.
	if err := os.WriteFile(configPath, []byte(enableJudge(t, text, `# argv = ["claude"`)), 0600); err != nil {
		t.Fatal(err)
	}
	node, err := config.LoadNode(filepath.Join(dir, "node.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.Validate(cfg, node.Name); err != nil {
		t.Fatal(err)
	}
	wantArgv := []string{"claude", "-p", "--tools", "", "--strict-mcp-config", "--no-session-persistence", "--model", "haiku"}
	if len(cfg.Judge.Chain) != 1 || strings.Join(cfg.Judge.Chain[0].Argv, "\x00") != strings.Join(wantArgv, "\x00") || cfg.Judge.Chain[0].Timeout != "90s" {
		t.Fatalf("judge chain = %+v", cfg.Judge.Chain)
	}
}

func TestInitStarterConfigWithoutJudgeCLI(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	dir := t.TempDir()
	code, out, stderr := run(t, []string{"init", "--dir", dir}, "", cli.Deps{})
	if code != 0 {
		t.Fatalf("init = %d, %s", code, stderr)
	}
	if !strings.Contains(out, "1. no judge CLI found: install one of claude/codex/ollama or see docs/judges.md\n") {
		t.Errorf("next steps = %s", out)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), "# not found on PATH"); n != 3 || strings.Contains(string(raw), "# detected:") {
		t.Errorf("judge annotations: not found = %d\n%s", n, raw)
	}
	nodeRaw, err := os.ReadFile(filepath.Join(dir, "node.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(nodeRaw), `# corpus_dir = "~/.local/state/acdm/corpus"`) {
		t.Errorf("node.toml missing corpus_dir hint:\n%s", nodeRaw)
	}
}
