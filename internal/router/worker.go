package router

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/driver"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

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
	for _, channel := range slices.Sorted(maps.Keys(channels)) {
		if ctx.Err() != nil {
			failures = append(failures, ctx.Err())
			break
		}
		byHandle := channels[channel]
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
			if ctx.Err() != nil {
				break
			}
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
