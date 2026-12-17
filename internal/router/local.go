package router

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/driver"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

// LocalStore supplies admission and shared-handle checks for an owner that
// manages its own delivery checkpoints.
type LocalStore interface {
	GetEscalation(context.Context, string) (types.Escalation, error)
	AdmissionStore
	HandleInUse(ctx context.Context, channel, handle, excludeDeliveryID string) (bool, error)
}

type admissionStoreError struct{ error }

// NewLocal dispatches one driver operation at a time. The caller owns
// lifecycle, answer tokens, fallback, and retries.
func NewLocal(node string, cfg *config.Config, drivers map[string]types.Driver, store LocalStore, clock types.Clock) *Router {
	r := New(node, cfg, drivers, nil, nil, clock, nil)
	r.admission, r.local = store, store
	return r
}

func (r *Router) admit(ctx context.Context, env types.Envelope, del types.Delivery, ch config.ChannelConfig, d types.Driver) (string, bool, error) {
	existing, err := r.activeHandle(ctx, env, del.Channel, ch, d)
	if err != nil {
		return "", false, admissionStoreError{fmt.Errorf("lookup active handle: %w", err)}
	}
	if ch.MaxOpen > 0 && !env.P0 {
		count, err := d.OpenCount(ctx, types.OpenCountRequest{Options: ch.Options})
		if err != nil {
			return "", false, err
		}
		if count.Open >= ch.MaxOpen && existing == "" {
			return "", true, nil
		}
	}
	if ch.MaxPer24H > 0 {
		sent, err := r.admission.SentSince(ctx, del.Channel, r.clock.Now().Add(-24*time.Hour), del.DeliveryID)
		if err != nil {
			return "", false, admissionStoreError{fmt.Errorf("count recent deliveries: %w", err)}
		}
		if sent >= ch.MaxPer24H {
			return "", true, nil
		}
	}
	return existing, false, nil
}

func (r *Router) deliveryOptions(ch config.ChannelConfig, project string) map[string]any {
	options := maps.Clone(ch.Options)
	if source := r.cfg.Projects[project].PacketTemplate; source != "" {
		if options == nil {
			options = make(map[string]any)
		}
		if _, override := options["packet_template"]; !override {
			options["packet_template"] = source
		}
	}
	return options
}

// humanBy returns when the human's window closes: the later of the agent's
// deadline and the channel's minimum human TTL from now.
func humanBy(ch config.ChannelConfig, env types.Envelope, now time.Time) *time.Time {
	ttl := ch.HumanTTL()
	if ttl <= 0 {
		return env.Deadline
	}
	by := now.Add(ttl).UTC()
	if env.Deadline != nil && env.Deadline.After(by) {
		by = *env.Deadline
	}
	return &by
}

func (r *Router) Deliver(ctx context.Context, channel string, req types.DeliverRequest, notice string) (types.DeliverResponse, error) {
	return r.deliver(ctx, channel, req, notice, false)
}

func (r *Router) Notify(ctx context.Context, channel string, req types.DeliverRequest, notice string) (types.DeliverResponse, error) {
	return r.deliver(ctx, channel, req, notice, true)
}

func (r *Router) deliver(ctx context.Context, channel string, req types.DeliverRequest, notice string, notification bool) (types.DeliverResponse, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ch, d := r.cfg.Channels[channel], r.drivers[channel]
	if d == nil {
		return types.DeliverResponse{}, unavailable(channel)
	}
	if ch.Home != "" && ch.Home != "*" && ch.Home != r.node {
		// The proxy's home owns admission, rendering, and handle selection.
		req.Options, req.Notice, req.Notification = nil, notice, notification
		return d.Deliver(ctx, req)
	}
	if gate, ok := r.local.(interface{ LockLocalDelivery(string) func() }); ok {
		unlock := gate.LockLocalDelivery(channel)
		defer unlock()
	}
	req.Options = r.deliveryOptions(ch, req.Envelope.Project)
	req.HumanBy = humanBy(ch, req.Envelope, r.clock.Now())
	// Notifications have no answer token, and must be able to report a
	// breaker even when the notification channel is itself at capacity.
	if !notification {
		del := types.Delivery{Channel: channel, DeliveryID: req.DeliveryID}
		existing, deferred, err := r.admit(ctx, req.Envelope, del, ch, d)
		if err != nil {
			var readErr admissionStoreError
			if errors.As(err, &readErr) {
				err = fmt.Errorf("%w: %w", types.ErrTransient, readErr.error)
			}
			return types.DeliverResponse{}, err
		}
		if deferred {
			return types.DeliverResponse{Status: types.DeliveryDeferred}, nil
		}
		req.ExistingHandle = existing
	}
	req.Notice = notice
	req.Notification = notification
	if ch.Driver == "exec" || notice != "" {
		packet, err := driver.RenderPacket(req)
		if err != nil {
			return types.DeliverResponse{}, err
		}
		req.RenderedPacket = packet
		if notice != "" {
			req.RenderedPacket += "\n\n" + notice
			// Mask the configured template so built-in drivers keep the notice.
			if req.Options == nil {
				req.Options = make(map[string]any)
			}
			req.Options["packet_template"] = ""
		}
	}
	return d.Deliver(ctx, req)
}

func (r *Router) Find(ctx context.Context, channel string, req types.FindRequest) (types.FindResponse, error) {
	if d := r.drivers[channel]; d != nil {
		return d.Find(ctx, req)
	}
	return types.FindResponse{}, unavailable(channel)
}

// Deaf reports whether the selected peer driver has timed out of health checks.
func (r *Router) Deaf(channel string) bool {
	driver, ok := r.drivers[channel].(interface{ Deaf() bool })
	return ok && driver.Deaf()
}

func (r *Router) Withdraw(ctx context.Context, channel string, req types.WithdrawRequest) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	d := r.drivers[channel]
	if d == nil {
		return unavailable(channel)
	}
	inUse, err := r.local.HandleInUse(ctx, channel, req.Handle, req.DeliveryID)
	if err != nil || inUse {
		return err
	}
	return d.Withdraw(ctx, req)
}

func unavailable(channel string) error {
	return fmt.Errorf("%w: channel %q has no driver", types.ErrPermanent, channel)
}
