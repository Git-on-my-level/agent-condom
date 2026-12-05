package cli_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"os"
	"path/filepath"
	"runtime"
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
