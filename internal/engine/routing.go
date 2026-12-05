package engine

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

var deliveryBackoff = [...]time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute}

func (e *Engine) route(ctx context.Context, item types.Escalation, chain []string, condition string) error {
	if item.State == types.StateReceived {
		if err := e.db.StartRouting(ctx, item.ID); err != nil {
			return err
		}
	}
	for i, channel := range chain {
		id := item.ID + ":delivery:" + strconv.Itoa(i)
		d, err := e.db.GetDelivery(ctx, id)
		switch {
		case errors.Is(err, store.ErrNotFound):
			d = types.Delivery{DeliveryID: id, EscalationID: item.ID, Channel: channel, ChainIndex: i}
		case err != nil:
			return err
		case d.Status == types.DeliveryFailed && condition == "":
			continue
		}
		if d.NextRetryAt != nil && e.opts.Clock.Now().Before(*d.NextRetryAt) {
			// A pending retry follows a known transient failure. Once the
			// home is deaf, advance without waiting for its retry deadline.
			// Uncertain deliveries still need reconciliation.
			health, ok := e.router.(interface{ Deaf(string) bool })
			if d.Status != types.DeliveryPending || !ok || !health.Deaf(channel) {
				return nil
			}
			d.Status, d.NextRetryAt = types.DeliveryFailed, nil
			if err := e.db.RecordDelivery(ctx, d); err != nil {
				return err
			}
			continue
		}
		status, err := e.attemptDelivery(ctx, item, d, condition)
		if err != nil || status != types.DeliveryFailed {
			return err
		}
	}
	if condition != "" {
		// Bounce loops route to a human, so keep the packet open and try
		// the same alert chain on the next tick if no channel accepted it.
		return fmt.Errorf("%s alert chain has no available channel", condition)
	}
	current, err := e.db.GetEscalation(ctx, item.ID)
	if err != nil || current.Closed != nil {
		return err
	}
	alert := AlertNotification{ID: item.ID + ":undeliverable", Condition: "undeliverable", Packet: current}
	if err := e.notify(ctx, alert); err != nil {
		return err
	}
	_, err = e.close(ctx, item.ID, types.ClosedInfo{
		State: types.ClosedUndeliverable, Reason: "delivery chain exhausted",
	})
	return err
}

func (e *Engine) attemptDelivery(ctx context.Context, item types.Escalation, d types.Delivery, condition string) (types.DeliveryStatus, error) {
	channel := e.opts.Config.Channels[d.Channel]
	if d.Status == types.DeliveryPending && d.NextRetryAt == nil || d.Status == types.DeliveryUncertain {
		status, err := e.reconcileDelivery(ctx, d, condition)
		if err != nil || status != "" {
			return status, err
		}
	}
	token, err := e.db.BeginDelivery(ctx, d)
	if err != nil {
		return "", err
	}
	d.Attempts++
	d.NextRetryAt = nil
	callCtx, cancel := e.channelContext(ctx, d.Channel)
	result, err := e.router.Deliver(callCtx, d.Channel, RouteRequest{
		DeliverRequest: types.DeliverRequest{
			DeliveryID: d.DeliveryID, EscalationID: item.ID, Envelope: item.Envelope,
			Judged: *item.Judged, Options: channel.Options, AnswerToken: token,
		},
		AlertCondition: condition,
	})
	ctxErr := callCtx.Err()
	cancel()
	if ctx.Err() != nil {
		// Keep the durable pending row for Find on the next startup.
		return "", ctx.Err()
	}
	switch {
	case errors.Is(err, types.ErrUncertain) || errors.Is(ctxErr, context.DeadlineExceeded):
		// Keep pending until Find succeeds so the same token remains valid.
		d.Status = types.DeliveryPending
		return e.reconcileDelivery(ctx, d, condition)
	case errors.Is(err, types.ErrTransient) && d.Attempts <= len(deliveryBackoff):
		d.Status = types.DeliveryPending
		retry := e.opts.Clock.Now().Add(deliveryBackoff[d.Attempts-1])
		d.NextRetryAt = &retry
	case err != nil:
		d.Status = types.DeliveryFailed
	case result.Status == types.DeliveryDelivered && result.Handle != "":
		d.Status, d.Handle, d.URL = types.DeliveryDelivered, result.Handle, result.URL
	case result.Status == types.DeliveryDeferred:
		// Waiting at channel capacity is not a delivery failure; preserve the failure/uncertain budget.
		if d.Attempts > 0 {
			d.Attempts--
		}
		d.Status = types.DeliveryDeferred
	default:
		d.Status = types.DeliveryFailed
	}
	return d.Status, e.db.RecordDelivery(ctx, d)
}

// reconcileDelivery returns an empty status when an uncertain attempt may be retried.
func (e *Engine) reconcileDelivery(ctx context.Context, d types.Delivery, condition string) (types.DeliveryStatus, error) {
	callCtx, cancel := e.channelContext(ctx, d.Channel)
	defer cancel()
	found, err := e.router.Find(callCtx, d.Channel, types.FindRequest{
		DeliveryID: d.DeliveryID, Options: e.opts.Config.Channels[d.Channel].Options,
	})
	if errors.Is(err, types.ErrPermanent) {
		d.Status, d.NextRetryAt = types.DeliveryFailed, nil
		return d.Status, e.db.RecordDelivery(ctx, d)
	}
	if err != nil {
		return "", err
	}
	if found.Handle != nil && *found.Handle != "" {
		d.Status, d.Handle, d.NextRetryAt = types.DeliveryDelivered, *found.Handle, nil
		return d.Status, e.db.RecordDelivery(ctx, d)
	}
	if d.Status == types.DeliveryUncertain {
		return "", nil
	}
	return e.recordUncertain(ctx, d, condition)
}

func (e *Engine) recordUncertain(ctx context.Context, d types.Delivery, condition string) (types.DeliveryStatus, error) {
	d.Status = types.DeliveryFailed
	if d.Attempts < 2 || condition != "" {
		d.Status = types.DeliveryUncertain
		retry := e.opts.Clock.Now().Add(10 * time.Minute)
		d.NextRetryAt = &retry
	}
	return d.Status, e.db.RecordDelivery(ctx, d)
}

func (e *Engine) channelContext(ctx context.Context, channel string) (context.Context, context.CancelFunc) {
	timeout, err := time.ParseDuration(e.opts.Config.Channels[channel].AckTimeout)
	if err != nil || timeout <= 0 {
		timeout = 30 * time.Second
	}
	return context.WithTimeout(ctx, timeout)
}

func (e *Engine) notify(ctx context.Context, alert AlertNotification) error {
	var all error
	for _, channel := range e.opts.Config.Alerts.Chain {
		callCtx, cancel := e.channelContext(ctx, channel)
		err := e.router.Alert(callCtx, channel, alert)
		cancel()
		if err == nil {
			return nil
		}
		all = errors.Join(all, err)
	}
	return errors.Join(fmt.Errorf("%s alert could not be delivered", alert.Condition), all)
}

// Notify publishes an alert through the configured fallback chain.
func (e *Engine) Notify(ctx context.Context, alert AlertNotification) error {
	return e.notify(ctx, alert)
}

func (e *Engine) tryWithdraw(ctx context.Context, list []types.Delivery, reason string) {
	for _, d := range list {
		if d.Handle != "" {
			// The durable record stays pending for the next tick on failure.
			_ = e.withdrawDelivery(ctx, d, reason, false)
		}
	}
}

func (e *Engine) recoverWithdrawals(ctx context.Context) error {
	list, err := e.db.PendingWithdrawals(ctx)
	if err != nil {
		return err
	}
	var all error
	for _, d := range list {
		item, err := e.db.GetEscalation(ctx, d.EscalationID)
		if err == nil {
			err = e.withdrawDelivery(ctx, d, string(item.Closed.State), true)
		}
		all = errors.Join(all, err)
	}
	return all
}

func (e *Engine) withdrawDelivery(ctx context.Context, d types.Delivery, reason string, find bool) error {
	e.withdrawMu.Lock()
	defer e.withdrawMu.Unlock()
	current, err := e.db.GetDelivery(ctx, d.DeliveryID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil || current.Status == types.DeliveryWithdrawn {
		return err
	}
	channel := e.opts.Config.Channels[current.Channel]
	if find && current.Handle == "" && (current.NextRetryAt == nil || current.Status == types.DeliveryUncertain) {
		callCtx, cancel := e.channelContext(ctx, current.Channel)
		result, err := e.router.Find(callCtx, current.Channel, types.FindRequest{DeliveryID: current.DeliveryID, Options: channel.Options})
		cancel()
		if err != nil {
			return err
		}
		if result.Handle != nil {
			current.Handle = *result.Handle
		}
	}
	if current.Handle != "" {
		callCtx, cancel := e.channelContext(ctx, current.Channel)
		err := e.router.Withdraw(callCtx, current.Channel, types.WithdrawRequest{
			Handle: current.Handle, Reason: reason, Options: channel.Options,
		})
		cancel()
		if err != nil {
			return err
		}
	}
	return e.db.MarkDeliveryWithdrawn(ctx, current.DeliveryID)
}
