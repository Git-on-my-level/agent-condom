// Package peer implements the node-to-node HTTPS protocol.
package peer

import (
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
)

const keyPrefix = "ed25519:"

func EncodePublicKey(key ed25519.PublicKey) string {
	return keyPrefix + base64.StdEncoding.EncodeToString(key)
}

func ParsePublicKey(pin string) (ed25519.PublicKey, error) {
	encoded, ok := strings.CutPrefix(pin, keyPrefix)
	if !ok {
		// Initial versions of acdm init wrote unprefixed hexadecimal pins.
		key, err := hex.DecodeString(pin)
		if err == nil && len(key) == ed25519.PublicKeySize {
			return ed25519.PublicKey(key), nil
		}
	}
	key, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if !ok || err != nil || len(key) != ed25519.PublicKeySize {
		return nil, errors.New("expected ed25519:<base64> public key")
	}
	return ed25519.PublicKey(key), nil
}

// LoadIdentity loads the files written by acdm init without modifying them.
func LoadIdentity(dir string) (tls.Certificate, error) {
	key := filepath.Join(dir, "node.key")
	info, err := os.Lstat(key)
	if err != nil {
		return tls.Certificate{}, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return tls.Certificate{}, errors.New("node.key must be a regular file with mode 0600")
	}
	identity, err := tls.LoadX509KeyPair(filepath.Join(dir, "node.crt"), key)
	if err != nil {
		return tls.Certificate{}, err
	}
	if _, ok := identity.PrivateKey.(ed25519.PrivateKey); !ok {
		return tls.Certificate{}, errors.New("node.key must be ed25519")
	}
	return identity, nil
}

// Pins is an immutable snapshot of configured peer identities.
type Pins struct {
	names map[string]string
	keys  map[string]ed25519.PublicKey
}

func NewPins(nodes []config.Node) (*Pins, error) {
	pins := &Pins{names: make(map[string]string), keys: make(map[string]ed25519.PublicKey)}
	seen := make(map[string]bool)
	for _, node := range nodes {
		if node.Name == "" || seen[node.Name] {
			return nil, fmt.Errorf("invalid or duplicate node name %q", node.Name)
		}
		seen[node.Name] = true
		if node.Retired || node.PublicKey == "" {
			continue
		}
		key, err := ParsePublicKey(node.PublicKey)
		if err != nil {
			return nil, fmt.Errorf("node %q: %w", node.Name, err)
		}
		if other, exists := pins.names[string(key)]; exists {
			return nil, fmt.Errorf("nodes %q and %q share a public key", other, node.Name)
		}
		pins.names[string(key)] = node.Name
		pins.keys[node.Name] = key
	}
	for _, node := range nodes {
		if node.Retired && node.PublicKey != "" {
			key, err := ParsePublicKey(node.PublicKey)
			if err != nil {
				return nil, fmt.Errorf("retired node %q: %w", node.Name, err)
			}
			if active := pins.names[string(key)]; active != "" {
				return nil, fmt.Errorf("active node %q shares a retired key", active)
			}
		}
	}
	return pins, nil
}

// PeerName maps the certificate key to a config name, independent of the
// certificate subject and network address.
func (p *Pins) PeerName(cert *x509.Certificate) (string, error) {
	key, ok := cert.PublicKey.(ed25519.PublicKey)
	if !ok {
		return "", errors.New("peer certificate must use ed25519")
	}
	name, ok := p.names[string(key)]
	if !ok {
		return "", errors.New("peer certificate key is not pinned")
	}
	now := time.Now()
	if now.Before(cert.NotBefore) || now.After(cert.NotAfter) {
		return "", errors.New("peer certificate outside validity period")
	}
	return name, nil
}

func (p *Pins) verify(expected string) func([][]byte, [][]*x509.Certificate) error {
	return func(raw [][]byte, _ [][]*x509.Certificate) error {
		if len(raw) == 0 {
			return errors.New("peer certificate required")
		}
		cert, err := x509.ParseCertificate(raw[0])
		if err != nil {
			return err
		}
		name, err := p.PeerName(cert)
		if err != nil {
			return err
		}
		if expected != "" && name != expected {
			return fmt.Errorf("unexpected peer identity %q", name)
		}
		return nil
	}
}

// ServerTLS requires a certificate and uses only configured pins for trust.
func (p *Pins) ServerTLS(identity tls.Certificate) *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{identity},
		ClientAuth: tls.RequireAnyClientCert, VerifyPeerCertificate: p.verify(""),
		SessionTicketsDisabled: true,
	}
}

// ClientTLS pins the specific destination, even when another configured peer
// presents a certificate at its address.
func (p *Pins) ClientTLS(identity tls.Certificate, node string) (*tls.Config, error) {
	if _, ok := p.keys[node]; !ok {
		return nil, fmt.Errorf("no active public key for node %q", node)
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{identity},
		// The pin callback supplies all authentication without hostname or CA checks.
		InsecureSkipVerify: true, VerifyPeerCertificate: p.verify(node),
		SessionTicketsDisabled: true,
	}, nil
}
