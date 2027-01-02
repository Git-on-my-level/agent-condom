package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/driver"
	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

type deskRouter interface{ Desk(string) *driver.Desk }

type attributionSkipError struct{ err error }

func (e attributionSkipError) Error() string { return e.err.Error() }
func (e attributionSkipError) Unwrap() error { return e.err }

// Run even with no active deliveries. A direct answer can correct a relay
// long after the originating escalation left the active poll set.
func (e *Engine) deskEvents(ctx context.Context, wake bool) (map[string]bool, error) {
	backlog := make(map[string]bool)
	r, ok := e.router.(deskRouter)
	if !ok {
		return nil, nil
	}
	var all error
	for _, channel := range slices.Sorted(maps.Keys(e.opts.Config.Channels)) {
		if !e.opts.Config.Channels[channel].IsDesk() || (!wake && e.opts.Clock.Now().Before(e.deskAfter[channel])) {
			continue
		}
		desk := r.Desk(channel)
		if desk == nil {
			continue
		}
		if err := e.readDeskEvents(ctx, channel, desk, backlog); err != nil {
			var skipped attributionSkipError
			if !errors.As(err, &skipped) {
				e.deskAfter[channel] = e.opts.Clock.Now().Add(time.Minute)
			}
			if !errors.Is(err, driver.ErrNoDeskEvents) {
				all = errors.Join(all, fmt.Errorf("Desk events %s: %w", channel, err))
			}
		}
	}
	return backlog, all
}

func (e *Engine) readDeskEvents(ctx context.Context, channel string, desk *driver.Desk, backlog map[string]bool) error {
	key := "desk-cursor:" + channel
	var after int64
	raw, err := e.db.GetKV(ctx, key)
	if err == nil {
		after, err = strconv.ParseInt(raw, 10, 64)
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	// Commit a page only after each transition and its callback are durable.
	// Replaying a partially processed page is safe. Yield to other worker
	// phases between pages, even during a large initial replay.
	page, err := desk.Events(ctx, after, 0)
	if err != nil {
		return err
	}
	var skipped error
	for _, event := range page.Events {
		if event.AskID == "" || (event.Kind != "reply" && event.Kind != "decide" && event.Kind != "answer.corrected") {
			continue
		}
		d, err := e.db.DeliveryByHandle(ctx, channel, driver.DeskEventHandle(event))
		if errors.Is(err, store.ErrNotFound) {
			// A crash after POST but before recording its handle leaves a pending
			// delivery. Let Find reconcile it before acknowledging this page.
			var state struct {
				DeliveryID string `json:"delivery_id"`
			}
			if json.Unmarshal(event.RequestState, &state) == nil && state.DeliveryID != "" {
				pending, err := e.db.GetDelivery(ctx, state.DeliveryID)
				if err != nil && !errors.Is(err, store.ErrNotFound) {
					return errors.Join(skipped, err)
				}
				if pending.Channel == channel && (pending.Status == types.DeliveryPending || pending.Status == types.DeliveryUncertain) {
					now := e.opts.Clock.Now()
					if pending.NextRetryAt != nil && pending.NextRetryAt.After(now) {
						e.deskAfter[channel] = *pending.NextRetryAt
					} else {
						e.deskAfter[channel] = now.Add(time.Minute)
					}
					return nil
				}
			}
			continue
		}
		if err != nil {
			return errors.Join(skipped, err)
		}
		p, err := driver.DeskEventResult(event)
		if err != nil {
			return errors.Join(skipped, err)
		}
		if err = e.applyResult(ctx, d, p, &event); err != nil {
			if errors.Is(err, store.ErrAnswerAttribution) {
				log.Printf("acdm: Desk events %s: skipping seq %d for delivery %s: %v", channel, event.Seq, d.DeliveryID, err)
				skipped = errors.Join(skipped, fmt.Errorf("seq %d (%s): %w", event.Seq, d.DeliveryID, err))
				continue
			}
			return errors.Join(skipped, err)
		}
	}
	if page.NextCursor > after {
		if err = e.db.SetKV(ctx, key, strconv.FormatInt(page.NextCursor, 10)); err != nil {
			return errors.Join(skipped, err)
		}
	}
	delete(e.deskAfter, channel)
	if page.HasMore {
		backlog[channel] = true
		e.WakeANX()
	} else if page.NextPollMS > 0 {
		e.deskAfter[channel] = e.opts.Clock.Now().Add(time.Duration(min(page.NextPollMS, 60000)) * time.Millisecond)
	}
	if skipped != nil {
		return attributionSkipError{err: skipped}
	}
	return nil
}

func (e *Engine) applyResult(ctx context.Context, d types.Delivery, p types.PollResult, event *types.DeskEvent) error {
	ch := e.opts.Config.Channels[d.Channel]
	if ch.IsDesk() && ch.Options["sync_external"] == true && (p.State == types.PollAnswered || p.PendingFollowUp != nil) {
		item, err := e.db.GetEscalation(ctx, d.EscalationID)
		if err != nil {
			return err
		}
		if driver.HasMulticaIssue(item.Envelope) {
			p.FallbackCallback = &types.CallbackSpec{Type: "multica"}
		}
	}
	var transition store.Transition
	var err error
	if event != nil {
		transition, err = e.db.ApplyDeskEvent(ctx, d, p, *event)
	} else {
		transition, err = e.db.ApplyPoll(ctx, d, p)
	}
	if err == nil && len(transition.Withdraw) > 0 {
		e.tryWithdraw(ctx, transition.Withdraw, cmp.Or(p.ExternalClosure, string(transition.Escalation.Closed.State)))
	}
	return err
}

// Reply sends an agent message to a single live Desk delivery. The caller
// cannot supply a handle or override the channel's identity.
func (e *Engine) Reply(ctx context.Context, id, body string, version int64) error {
	if strings.TrimSpace(body) == "" || version < 0 {
		return types.ErrRejected
	}
	item, err := e.db.GetEscalation(ctx, id)
	if err != nil {
		return err
	}
	if item.Closed != nil {
		return &store.AlreadyClosedError{Closed: *item.Closed}
	}
	deliveries, err := e.db.ListDeliveries(ctx, id)
	if err != nil {
		return err
	}
	var target types.Delivery
	for _, d := range deliveries {
		if d.Status != types.DeliveryDelivered || !e.opts.Config.Channels[d.Channel].IsDesk() || strings.HasPrefix(d.Handle, "event:") {
			continue
		}
		if target.Handle != "" {
			return fmt.Errorf("%w: multiple live Desk deliveries", types.ErrRejected)
		}
		target = d
	}
	r, ok := e.router.(deskRouter)
	if target.Handle == "" || !ok || r.Desk(target.Channel) == nil {
		return fmt.Errorf("%w: no active local Desk delivery", types.ErrRejected)
	}
	return r.Desk(target.Channel).Reply(ctx, target.Handle, body, version)
}
