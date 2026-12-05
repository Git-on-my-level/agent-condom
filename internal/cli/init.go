package cli

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/peer"
)

var nodeName = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)

func (c command) init(args []string) (int, error) {
	flags := c.flags("init")
	name := flags.String("name", "node", "node name")
	dir := flags.String("dir", "", "destination directory")
	if err := parse(flags, args, 0, 0, "init [--name NAME] [--dir DIR]"); err != nil {
		return 2, err
	}
	if !nodeName.MatchString(*name) {
		return 2, errors.New("node name must be a DNS label")
	}

	nodePath, configPath := c.NodePath, c.ConfigPath
	if *dir != "" {
		nodePath = filepath.Join(*dir, filepath.Base(nodePath))
		configPath = filepath.Join(*dir, filepath.Base(configPath))
	}
	keyPath := filepath.Join(filepath.Dir(nodePath), "node.key")
	certPath := filepath.Join(filepath.Dir(nodePath), "node.crt")
	public, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return 0, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return 0, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return 0, err
	}
	now := time.Now()
	cert := &x509.Certificate{
		SerialNumber: new(big.Int).Add(serial, big.NewInt(1)),
		Subject:      pkix.Name{CommonName: *name},
		DNSNames:     []string{*name},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore:    now.Add(-5 * time.Minute),
		NotAfter:     now.AddDate(1, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
	}
	certDER, err := x509.CreateCertificate(rand.Reader, cert, cert, public, key)
	if err != nil {
		return 0, err
	}
	node := fmt.Sprintf("name = %q\nlisten_local = %q\n", *name, config.DefaultListenLocal)
	fleet := fmt.Sprintf(starterConfig, *name, peer.EncodePublicKey(public))

	files := []initFile{
		{keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})},
		{certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})},
		{nodePath, []byte(node)},
		{configPath, []byte(fleet)},
	}
	if err := writeInitFiles(files); err != nil {
		return 0, err
	}
	fmt.Fprintf(c.Out, "Created %s, %s, %s, and %s. Configure the local exec driver before serving.\n", nodePath, configPath, keyPath, certPath)
	return 0, nil
}

type initFile struct {
	path string
	data []byte
}

func writeInitFiles(files []initFile) (err error) {
	created := make([]string, 0, len(files))
	defer func() {
		if err != nil {
			for _, path := range created {
				err = errors.Join(err, os.Remove(path))
			}
		}
	}()
	for _, file := range files {
		if err := os.MkdirAll(filepath.Dir(file.path), 0700); err != nil {
			return err
		}
		out, err := os.OpenFile(file.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		created = append(created, file.path)
		_, writeErr := out.Write(file.data)
		if err := errors.Join(writeErr, out.Close()); err != nil {
			return err
		}
	}
	return nil
}

const starterConfig = `version = 1

[[node]]
name = %q
public_key = %q

[judge]
final = "escalate"

[alerts]
chain = ["local"]

[channel.local]
driver = "exec"
home = "*"
# Set argv to a local executable that implements the channel driver contract.

[project.default]
extends = "builtin:minimal"
mode = "shadow"

[[project.default.route]]
chain = ["local"]
`
