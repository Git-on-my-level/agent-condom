package app

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/engine"
	"github.com/Git-on-my-level/agent-condom/internal/peer"
	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

type localDrivers map[string]types.Driver

func (d localDrivers) LocalDriver(channel string) types.Driver { return d[channel] }

type homeAdmission struct {
	*store.Store
	*peer.HomeDispatch
}

func (a homeAdmission) SentSince(ctx context.Context, channel string, since time.Time, excludeDeliveryID string) (int, error) {
	local, err := a.Store.SentSince(ctx, channel, since, excludeDeliveryID)
	if err != nil {
		return 0, err
	}
	remote, err := a.RemoteSendsSince(ctx, channel, since, excludeDeliveryID)
	return local + remote, err
}

type peerNetwork struct {
	client   *peer.Client
	pins     *peer.Pins
	identity tls.Certificate
	hash     string
}

func hasRemoteNodes(node string, cfg *config.Config) bool {
	for _, remote := range cfg.Nodes {
		if remote.Name != node && !remote.Retired {
			return true
		}
	}
	return false
}

func openPeerNetwork(node *config.NodeConfig, cfg *config.Config) (*peerNetwork, error) {
	if node.ListenPeer == "" && !hasRemoteNodes(node.Name, cfg) {
		return nil, nil
	}
	dir := node.IdentityDir
	if dir == "" {
		dir = node.DataDir
	}
	identity, err := peer.LoadIdentity(dir)
	if err != nil {
		return nil, fmt.Errorf("peer identity (run acdm init before enrolling the node): %w", err)
	}
	pins, err := peer.NewPins(cfg.Nodes)
	if err != nil {
		return nil, err
	}
	for _, entry := range cfg.Nodes {
		if entry.Name != node.Name || entry.PublicKey == "" {
			continue
		}
		cert, err := x509.ParseCertificate(identity.Certificate[0])
		if err != nil {
			return nil, err
		}
		if name, err := pins.PeerName(cert); err != nil || name != node.Name {
			return nil, fmt.Errorf("peer identity does not match the active pin for %q", node.Name)
		}
	}
	hash, err := config.ConfigHash(cfg)
	if err != nil {
		return nil, err
	}
	client, err := peer.NewClient(node.Name, cfg.Nodes, pins, identity)
	if err != nil {
		return nil, err
	}
	return &peerNetwork{client: client, pins: pins, identity: identity, hash: hash}, nil
}

func peerNotification(record types.AlertRecord) engine.AlertNotification {
	alert := engine.AlertNotification{
		ID: record.ID, Condition: record.Condition,
		Packet: types.Escalation{ID: record.ID},
		Error:  strings.Join(record.ObjectIDs, ", "),
	}
	if record.LastAlertAt != nil {
		alert.ID += ":" + record.LastAlertAt.Format(time.RFC3339Nano)
	}
	return alert
}
