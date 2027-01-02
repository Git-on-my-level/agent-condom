// Package app assembles the daemon and offline evaluators.
package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/api"
	"github.com/Git-on-my-level/agent-condom/internal/cli"
	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/driver"
	"github.com/Git-on-my-level/agent-condom/internal/engine"
	"github.com/Git-on-my-level/agent-condom/internal/peer"
	"github.com/Git-on-my-level/agent-condom/internal/router"
	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

type Runtime struct {
	Clock            types.Clock
	TickInterval     time.Duration
	PeerTickInterval time.Duration
	Version          string
}

func (r Runtime) clock() types.Clock {
	if r.Clock != nil {
		return r.Clock
	}
	return types.RealClock{}
}

func (r Runtime) Serve(ctx context.Context, node *config.NodeConfig, cfg *config.Config) (err error) {
	if err := config.Validate(cfg, node.Name); err != nil {
		return err
	}
	var intakeToken string
	if cfg.HTTPIntake.Enabled {
		if intakeToken, err = cfg.HTTPIntake.Token(); err != nil {
			return err
		}
	}
	clock := r.clock()
	evaluation, err := newEvaluator(cfg, clock)
	if err != nil {
		return err
	}
	db, err := store.Open(ctx, store.Options{
		Node: node.Name, DataDir: node.DataDir, CorpusDir: node.CorpusDir, Clock: clock,
	})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()

	network, err := openPeerNetwork(node, cfg)
	if err != nil {
		return err
	}
	if network != nil {
		defer network.client.CloseIdleConnections()
	}
	drivers := make(localDrivers)
	for name, channel := range cfg.Channels {
		if !isLocal(channel, node.Name) {
			continue
		}
		d, err := driver.NewDriver(driver.WithChannelName(channel, name), driver.Dependencies{StateDir: node.DataDir, Clock: clock})
		if err != nil {
			return fmt.Errorf("channel %s: %w", name, err)
		}
		drivers[name] = d
	}
	var home *peer.HomeDispatch
	var monitor *peer.PeerMonitor
	var worker *engine.Engine
	var alerts *peer.PeerAlerts
	if network != nil {
		home = peer.NewHomeDispatch(node.Name, cfg.Channels, drivers, db, clock)
		alerts = peer.NewPeerAlerts(db, func(ctx context.Context, alert types.AlertRecord) error {
			return worker.Notify(ctx, peerNotification(alert))
		})
		monitor = peer.NewPeerMonitor(network.client, network.hash, clock, alerts)
		for name, channel := range cfg.Channels {
			if !isLocal(channel, node.Name) {
				drivers[name] = peer.NewHTTPPeerDriver(network.client, name, channel, monitor)
			}
		}
	}
	var admission router.LocalStore = db
	if home != nil {
		admission = homeAdmission{Store: db, HomeDispatch: home}
	}
	channels := channelRouter{router.NewLocal(node.Name, cfg, drivers, admission, clock)}
	worker, err = engine.New(db, evaluation, channels, engine.Options{
		Config: cfg, Clock: clock, CallbackPresets: cfg.Callbacks, AsyncWithdraw: true, StateDir: node.DataDir,
	})
	if err != nil {
		return err
	}
	svc := service{db: db, engine: worker, cfg: cfg, clock: clock, node: node.Name, home: home}
	if network != nil {
		svc.relay = peer.NewAnswerRelay(network.client, alerts, svc, clock)
	}

	version := cmp.Or(r.Version, "dev")
	var intakeHandler http.Handler
	if cfg.HTTPIntake.Enabled {
		intakeHandler, err = api.NewIntakeHandler(svc, api.IntakeOptions{
			Token: intakeToken, Version: version, MaxBodyBytes: cfg.HTTPIntake.MaxBodyBytes,
		})
		if err != nil {
			return err
		}
	}

	interval := r.TickInterval
	if interval == 0 {
		interval = time.Second
	}
	if interval < 0 {
		return errors.New("tick interval must be positive")
	}
	listener, err := api.ListenLocal(node.ListenLocal)
	if err != nil {
		return err
	}
	var peerListener net.Listener
	if node.ListenPeer != "" {
		peerListener, err = net.Listen("tcp", node.ListenPeer)
		if err != nil {
			return errors.Join(fmt.Errorf("listen_peer: %w", err), listener.Close())
		}
	}
	var intakeListener net.Listener
	if intakeHandler != nil {
		intakeListener, err = net.Listen("tcp", cfg.HTTPIntake.Listen)
		if err != nil {
			err = errors.Join(fmt.Errorf("http_intake.listen: %w", err), listener.Close())
			if peerListener != nil {
				err = errors.Join(err, peerListener.Close())
			}
			return err
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	report := func(err error) {
		if ctx.Err() == nil {
			log.Printf("acdm: %v", err)
		}
	}
	var workers sync.WaitGroup
	startWorker := func(run func()) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			run()
		}()
	}
	startWorker(func() {
		_ = worker.Run(ctx, interval, report)
	})
	if network != nil {
		startWorker(func() { monitor.Run(ctx, r.PeerTickInterval, report) })
		startWorker(func() { svc.relay.Run(ctx, r.PeerTickInterval, report) })
	}
	done := make(chan error, 3)
	servers := 0
	serve := func(run func() error) {
		servers++
		go func() { done <- run() }()
	}
	serve(func() error { return api.ServeListener(ctx, listener, svc) })
	if intakeListener != nil {
		log.Printf("acdm: HTTP intake listening on %s", intakeListener.Addr())
		serve(func() error {
			return api.ServeHTTP(ctx, intakeListener, &http.Server{Handler: intakeHandler, WriteTimeout: 40 * time.Second})
		})
	}
	if peerListener != nil {
		serve(func() error {
			return api.ServeHTTP(ctx, peerListener, &http.Server{
				TLSConfig: network.pins.ServerTLS(network.identity),
				Handler: peer.NewServer(peer.ServerOptions{
					Node: node.Name, Version: version, ConfigHash: network.hash,
					Channels: cfg.Channels, Projects: cfg.Projects, Pins: network.pins,
					Drivers: home, Status: db, Pending: db, Resolver: svc,
				}),
			})
		})
	}
	// The first server to stop takes the others with it.
	err = <-done
	cancel()
	for range servers - 1 {
		err = errors.Join(err, <-done)
	}
	workers.Wait()
	return err
}

func isLocal(channel config.ChannelConfig, node string) bool {
	return channel.Home == "*" || channel.Home == node
}

type channelRouter struct{ *router.Router }

func (r channelRouter) Deliver(ctx context.Context, channel string, req engine.RouteRequest) (types.DeliverResponse, error) {
	var notice string
	if req.AlertCondition != "" {
		notice = "Alert: " + req.AlertCondition
	}
	return r.Router.Deliver(ctx, channel, req.DeliverRequest, notice)
}

func (r channelRouter) Alert(ctx context.Context, channel string, alert engine.AlertNotification) error {
	envelope := alert.Packet.Envelope
	judged := types.Judged{Topic: alert.Condition, Urgency: types.UrgencyBlocking}
	if alert.Packet.Judged != nil {
		judged = *alert.Packet.Judged
		judged.Topic = alert.Condition + ": " + judged.Topic
	}
	details := "Alert: " + alert.Condition
	if alert.Error != "" {
		details += "\n" + alert.Error
	}
	if alert.CallbackID != "" {
		details += "\nCallback: " + alert.CallbackID
	}
	if alert.AnswerText != "" {
		details += "\nDecision: " + alert.AnswerText
	}
	if envelope.Question == "" {
		envelope.Question = alert.Condition
	}
	result, err := r.Router.Notify(ctx, channel, types.DeliverRequest{
		DeliveryID: alert.ID, EscalationID: alert.Packet.ID, Envelope: envelope, Judged: judged,
	}, details)
	if err == nil && result.Status == types.DeliverySettled {
		return nil
	}
	if err == nil && (result.Status != types.DeliveryDelivered || result.Handle == "") {
		err = fmt.Errorf("channel %s did not accept alert %s", channel, alert.Condition)
	}
	return err
}

var (
	_ cli.Runtime          = Runtime{}
	_ cli.Client           = (*api.Client)(nil)
	_ engine.ChannelRouter = channelRouter{}
	_ engine.ChannelPoller = channelRouter{}
)
