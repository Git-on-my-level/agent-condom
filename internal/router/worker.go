package router

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/driver"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

// Tick resumes recovery and retries and drains deferred queues in priority
// order. The owner should apply the returned results, even if another item
// encountered an error. This method starts no background workers.
func (r *Router) Tick(ctx context.Context) ([]Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.clock.Now()
	work, err := r.store.Ready(ctx, now)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(work, compareWork)
	var results []Result
	var failures []error
	for _, item := range work {
		if err := ctx.Err(); err != nil {
			return results, errors.Join(append(failures, err)...)
		}
		if item.Delivery.NextRetryAt != nil && now.Before(*item.Delivery.NextRetryAt) {
			continue
		}
		result, err := r.route(ctx, item)
		results = append(results, result)
		if err != nil {
			failures = append(failures, fmt.Errorf("route %s: %w", item.Escalation.ID, err))
		}
	}
	waiting, err := r.store.Ready(ctx, r.clock.Now())
	if err == nil {
		err = r.breakers(ctx, waiting)
	}
	return results, errors.Join(append(failures, err)...)
}

func compareWork(a, b Work) int {
	priority := func(w Work) int {
		if w.Escalation.Envelope.P0 || w.SkipJudge {
			return 0
		}
		return 1
	}
	if order := cmp.Compare(priority(a), priority(b)); order != 0 {
		return order
	}
	ad, bd := a.Escalation.Envelope.Deadline, b.Escalation.Envelope.Deadline
	switch {
	case ad != nil && bd == nil:
		return -1
	case ad == nil && bd != nil:
		return 1
	case ad != nil && bd != nil:
		if order := ad.Compare(*bd); order != 0 {
			return order
		}
	}
	if order := a.Escalation.CreatedAt.Compare(b.Escalation.CreatedAt); order != 0 {
		return order
	}
	return cmp.Compare(a.Escalation.ID, b.Escalation.ID)
}

func (r *Router) breakers(ctx context.Context, work []Work) error {
	if r.alert == nil {
		return nil
	}
	waiting := make(map[string][]string)
	for _, item := range work {
		if item.Delivery.Status != types.DeliveryDeferred {
			continue
		}
		subject := subjectKey(item.Escalation.Envelope)
		if subject == "" {
			subject = item.Escalation.ID
		}
		waiting[item.Delivery.Channel] = append(waiting[item.Delivery.Channel], subject)
	}
	for channel := range r.alerted {
		if len(waiting[channel]) == 0 {
			delete(r.alerted, channel)
		}
	}
	hours := r.cfg.Alerts.RepeatH
	if hours <= 0 {
		hours = 6
	}
	repeat := time.Duration(hours) * time.Hour
	var failures []error
	for channel, subjects := range waiting {
		now := r.clock.Now()
		if last, ok := r.alerted[channel]; ok && now.Sub(last) < repeat {
			continue
		}
		slices.Sort(subjects)
		if err := r.alert(ctx, Breaker{Channel: channel, Subjects: slices.Compact(subjects)}); err != nil {
			failures = append(failures, fmt.Errorf("alert for %s: %w", channel, err))
		} else {
			r.alerted[channel] = now
		}
	}
	return errors.Join(failures...)
}

// WithdrawDelivery withdraws one live handle. If two escalations share a
// handle, the caller should withhold this operation while the other is live.
func (r *Router) WithdrawDelivery(ctx context.Context, delivery types.Delivery, reason string) error {
	if delivery.Status != types.DeliveryDelivered || delivery.Handle == "" {
		return nil
	}
	d := r.drivers[delivery.Channel]
	if d == nil {
		return fmt.Errorf("no driver for channel %q", delivery.Channel)
	}
	return d.Withdraw(ctx, types.WithdrawRequest{
		Handle: delivery.Handle, Reason: reason, Options: r.cfg.Channels[delivery.Channel].Options,
	})
}

// PollAll groups live handles by channel and returns results keyed by
// delivery ID. The owner validates and applies each result. Results from
// successful channels are returned even if another channel failed.
func (r *Router) PollAll(ctx context.Context, deliveries []types.Delivery) (map[string]types.PollResult, error) {
	channels := make(map[string]map[string][]string)
	for _, d := range deliveries {
		if d.Status != types.DeliveryDelivered || d.Handle == "" {
			continue
		}
		if channels[d.Channel] == nil {
			channels[d.Channel] = make(map[string][]string)
		}
		channels[d.Channel][d.Handle] = append(channels[d.Channel][d.Handle], d.DeliveryID)
	}
	results := make(map[string]types.PollResult)
	var failures []error
	for channel, byHandle := range channels {
		// Failed reads must not spend the workspace wake budget every tick.
		// Do not hold the router lock during I/O or delay unrelated channels.
		r.mu.Lock()
		after := r.pollAfter[channel]
		r.mu.Unlock()
		if r.clock.Now().Before(after) {
			continue
		}
		d := r.drivers[channel]
		if d == nil {
			failures = append(failures, fmt.Errorf("no driver for channel %q", channel))
			continue
		}
		handles := make([]string, 0, len(byHandle))
		for handle := range byHandle {
			handles = append(handles, handle)
		}
		slices.Sort(handles)
		out, err := d.Poll(ctx, types.PollRequest{Handles: handles, Options: r.cfg.Channels[channel].Options})
		if err != nil {
			if r.cfg.Channels[channel].Driver == "exec" && errors.Is(err, types.ErrPermanent) {
				continue // Poll is optional for external drivers.
			}
			if ctx.Err() == nil {
				r.mu.Lock()
				r.pollAfter[channel] = r.clock.Now().Add(time.Minute)
				r.mu.Unlock()
			}
			failures = append(failures, fmt.Errorf("poll %s: %w", channel, err))
			continue
		}
		for handle, result := range out.Results {
			for _, id := range byHandle[handle] {
				results[id] = result
			}
		}
		anx, local := d.(*driver.ANXDriver)
		if !local || r.local == nil || r.cfg.Channels[channel].Options["sync_external"] != true {
			continue
		}
		r.mu.Lock()
		due := !r.clock.Now().Before(r.syncAfter[channel])
		if due {
			r.syncAfter[channel] = r.clock.Now().Add(2 * time.Minute)
		}
		r.mu.Unlock()
		if !due {
			continue
		}
		for _, del := range deliveries {
			if del.Channel != channel || del.Status != types.DeliveryDelivered || len(byHandle[del.Handle]) != 1 {
				continue
			}
			current, listed := results[del.DeliveryID]
			if listed && current.State != types.PollOpen {
				continue
			}
			item, err := r.local.GetEscalation(ctx, del.EscalationID)
			if err == nil && item.Closed == nil {
				var result types.PollResult
				result, err = anx.Reconcile(ctx, del, item.Envelope, listed)
				if result.ExternalClosure != "" || result.State == types.PollAnswered {
					results[del.DeliveryID] = result
				}
			}
			if err != nil {
				failures = append(failures, fmt.Errorf("reconcile %s: %w", del.DeliveryID, err))
			}
		}
	}
	return results, errors.Join(failures...)
}
