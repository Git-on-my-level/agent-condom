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

// staleReason is sent to the aged surface when an escalation moves on, so a
// session holding it can settle and free the channel's open slot.
const staleReason = "It stayed open past the channel's stale_after limit and moved to the async decision batch. " +
	"Settle this thread unless it owns other work; the decision itself is still open there."

// ageStale moves open escalations that have waited on a channel longer than
// its stale_after limit to that channel's stale_chain. The new delivery is
// made first; the old one is withdrawn only after it succeeds, so the
// escalation is never left without a live delivery. P0 items keep their slot.
func (e *Engine) ageStale(ctx context.Context) error {
	active, err := e.db.ActiveDeliveries(ctx)
	if err != nil || len(active) == 0 {
		return err
	}
	now := e.opts.Clock.Now()
	var all error
	for _, d := range active {
		if ctx.Err() != nil {
			return errors.Join(all, ctx.Err())
		}
		ch := e.opts.Config.Channels[d.Channel]
		if ch.StaleAfter == "" || len(ch.StaleChain) == 0 {
			continue
		}
		after, err := time.ParseDuration(ch.StaleAfter)
		// UpdatedAt is when the row became delivered; CreatedAt would count
		// time spent deferred behind max_open.
		if err != nil || after <= 0 || now.Sub(d.UpdatedAt) < after {
			continue
		}
		item, err := e.db.GetEscalation(ctx, d.EscalationID)
		if err != nil {
			all = errors.Join(all, ignoreClosed(err))
			continue
		}
		if item.Closed != nil || item.Judged == nil || item.Envelope.P0 {
			continue
		}
		if err := ignoreClosed(e.handoffStale(ctx, item, d, ch.StaleChain)); err != nil {
			all = errors.Join(all, fmt.Errorf("age %s: %w", item.ID, err))
		}
	}
	return all
}

func (e *Engine) handoffStale(ctx context.Context, item types.Escalation, from types.Delivery, chain []string) error {
	for i, channel := range chain {
		id := item.ID + ":stale:" + from.Channel + ":" + strconv.Itoa(i)
		next, err := e.db.GetDelivery(ctx, id)
		switch {
		case errors.Is(err, store.ErrNotFound):
			next = types.Delivery{DeliveryID: id, EscalationID: item.ID, Channel: channel, ChainIndex: from.ChainIndex}
		case err != nil:
			return err
		}
		switch next.Status {
		case types.DeliveryDelivered:
			return e.withdrawDelivery(ctx, from, staleReason, false)
		case types.DeliveryFailed, types.DeliveryRejected, types.DeliveryWithdrawn, types.DeliveryDismissed:
			continue
		}
		if next.NextRetryAt != nil && e.opts.Clock.Now().Before(*next.NextRetryAt) {
			return nil
		}
		status, err := e.attemptDelivery(ctx, item, next, "")
		if err != nil {
			return err
		}
		switch status {
		case types.DeliveryDelivered:
			return e.withdrawDelivery(ctx, from, staleReason, false)
		case types.DeliveryFailed, types.DeliveryRejected:
			continue
		default:
			// Pending, uncertain or deferred: keep the old slot until the next tick.
			return nil
		}
	}
	// Every stale channel failed: leave the original delivery in place.
	return nil
}
