package peer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const healthInterval = 30 * time.Second

const AlertConfigSkew = "config_skew"

type AlertStore interface {
	OpenAlert(context.Context, types.AlertRecord) error
	ClearAlert(context.Context, string) error
}

type HealthState struct {
	LastSuccess time.Time
	Skew        bool
	Failed      bool
}

type PeerMonitor struct {
	client   *Client
	hash     string
	clock    types.Clock
	started  time.Time
	timeouts map[string]time.Duration
	alerts   AlertStore
	checkMu  sync.Mutex
	mu       sync.RWMutex
	health   map[string]HealthState
}

func NewPeerMonitor(client *Client, configHash string, channels map[string]config.ChannelConfig, clock types.Clock, alerts AlertStore) *PeerMonitor {
	if clock == nil {
		clock = types.RealClock{}
	}
	timeouts := make(map[string]time.Duration)
	for _, ch := range channels {
		timeouts[ch.Home] = max(timeouts[ch.Home], ackTimeout(ch))
	}
	return &PeerMonitor{
		client: client, hash: configHash, clock: clock, alerts: alerts, started: clock.Now(),
		timeouts: timeouts, health: make(map[string]HealthState),
	}
}

func (m *PeerMonitor) Health(node string) HealthState {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.health[node]
}

// Deaf implements the router's home-level health check. It waits for every
// channel on the home to time out; individual proxies use their own timeout.
func (m *PeerMonitor) Deaf(home string) bool {
	return m.IsDeaf(home, m.timeouts[home])
}

// IsDeaf uses the channel's own timeout. Unchecked peers get one timeout
// from startup to establish their first successful health check.
func (m *PeerMonitor) IsDeaf(node string, timeout time.Duration) bool {
	if m.client.peers[node].client == nil {
		return true
	}
	if timeout <= 0 {
		timeout = defaultAckTimeout
	}
	state := m.Health(node)
	if !state.Failed {
		return false
	}
	last := state.LastSuccess
	if last.IsZero() {
		last = m.started
	}
	return m.clock.Now().Sub(last) >= timeout
}

// Check probes all peers concurrently. Network failures age the last success
// timestamp. A reachable peer with a different config raises a skew alert.
func (m *PeerMonitor) Check(ctx context.Context) error {
	m.checkMu.Lock()
	defer m.checkMu.Unlock()

	names := m.client.names()
	errs := make([]error, len(names))
	fanOut(names, func(i int, name string) {
		query, cancel := context.WithTimeout(ctx, peerQueryTimeout)
		defer cancel()
		health, err := m.probeHealth(query, name)
		if err != nil {
			if ctx.Err() == nil {
				m.mu.Lock()
				state := m.health[name]
				state.Failed = true
				m.health[name] = state
				m.mu.Unlock()
			}
			return
		}
		state := HealthState{LastSuccess: m.clock.Now(), Skew: health.ConfigHash != m.hash}
		m.mu.Lock()
		m.health[name] = state
		m.mu.Unlock()
		if m.alerts != nil {
			id := AlertConfigSkew + ":" + name
			if state.Skew {
				errs[i] = m.alerts.OpenAlert(ctx, types.AlertRecord{
					ID: id, Condition: AlertConfigSkew, RepeatH: 6, ObjectIDs: []string{name},
				})
			} else {
				errs[i] = m.alerts.ClearAlert(ctx, id)
			}
		}
	})
	return errors.Join(append(errs, ctx.Err())...)
}

func (m *PeerMonitor) probeHealth(ctx context.Context, name string) (types.PeerHealth, error) {
	var health types.PeerHealth
	err := m.client.request(ctx, name, http.MethodGet, "/v1/health", nil, &health)
	if err == nil && (!health.OK || health.Node != name) {
		err = errors.New("peer reported invalid or unhealthy status")
	}
	return health, err
}

// Run checks health immediately and then every 30 seconds until cancellation.
func (m *PeerMonitor) Run(ctx context.Context, interval time.Duration, report func(error)) {
	if interval <= 0 {
		interval = healthInterval
	}
	runPeriodic(ctx, interval, m.Check, report)
}

type FleetNodeStatus struct {
	Node        string            `json:"node"`
	Status      *types.PeerStatus `json:"status,omitempty"`
	Unreachable bool              `json:"unreachable,omitempty"`
	Health      *types.PeerHealth `json:"health,omitempty"`
	ConfigSkew  bool              `json:"config_skew,omitempty"`
}

// FleetStatus returns one entry per remote node, sorted by configured name.
func (m *PeerMonitor) FleetStatus(ctx context.Context) []FleetNodeStatus {
	names := m.client.names()
	results := make([]FleetNodeStatus, len(names))
	fanOut(names, func(i int, name string) {
		query, cancel := context.WithTimeout(ctx, peerQueryTimeout)
		defer cancel()
		var status types.PeerStatus
		err := m.client.request(query, name, http.MethodGet, "/v1/status", nil, &status)
		results[i] = FleetNodeStatus{Node: name, Unreachable: err != nil || status.Node != name}
		if !results[i].Unreachable {
			results[i].Status = &status
			if health, err := m.probeHealth(query, name); err == nil {
				results[i].Health = &health
				results[i].ConfigSkew = health.ConfigHash != m.hash
			}
		}
	})
	return results
}

func fanOut(names []string, call func(int, string)) {
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			call(i, name)
		}()
	}
	wg.Wait()
}

func runPeriodic(ctx context.Context, interval time.Duration, tick func(context.Context) error, report func(error)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := tick(ctx); err != nil && ctx.Err() == nil && report != nil {
			report(fmt.Errorf("peer tick: %w", err))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
