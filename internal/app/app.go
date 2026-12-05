// Package app assembles the single-node daemon and offline evaluators.
package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/api"
	"github.com/Git-on-my-level/agent-condom/internal/cli"
	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/driver"
	"github.com/Git-on-my-level/agent-condom/internal/engine"
	"github.com/Git-on-my-level/agent-condom/internal/router"
	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

type Runtime struct {
	Clock        types.Clock
	TickInterval time.Duration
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

	drivers := make(map[string]types.Driver)
	for name, channel := range cfg.Channels {
		if !isLocal(channel, node.Name) {
			continue
		}
		d, err := driver.NewDriver(channel, driver.Dependencies{StateDir: node.DataDir, Clock: clock})
		if err != nil {
			return fmt.Errorf("channel %s: %w", name, err)
		}
		drivers[name] = d
	}
	channels := channelRouter{router.NewLocal(node.Name, cfg, drivers, db, clock)}
	worker, err := engine.New(db, evaluation, channels, engine.Options{
		Config: cfg, Clock: clock, CallbackPresets: cfg.Callbacks, AsyncWithdraw: true,
	})
	if err != nil {
		return err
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
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- worker.Run(ctx, interval, func(err error) {
			if ctx.Err() == nil {
				log.Printf("acdm tick: %v", err)
			}
		})
	}()
	err = api.ServeListener(ctx, listener, service{db: db, engine: worker, cfg: cfg, clock: clock, node: node.Name})
	cancel()
	if workerErr := <-done; !errors.Is(workerErr, context.Canceled) && !errors.Is(workerErr, context.DeadlineExceeded) {
		err = errors.Join(err, workerErr)
	}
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
