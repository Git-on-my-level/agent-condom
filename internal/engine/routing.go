package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

var deliveryBackoff = [...]time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute}

const maxWithdrawalAttempts = 12

func (e *Engine) route(ctx context.Context, item types.Escalation, chain []string, condition string) error {
	if item.State == types.StateReceived {
		if err := e.db.StartRouting(ctx, item.ID); err != nil {
			return err
		}
		item.State = types.StateRouting
	}
	prefix := item.ID + ":delivery:"
	if condition != "" {
		prefix = item.ID + ":" + condition + ":delivery:"
	}
	rejected := false
	for i, channel := range chain {
		id := prefix + strconv.Itoa(i)
		d, err := e.db.GetDelivery(ctx, id)
		switch {
		case errors.Is(err, store.ErrNotFound):
			d = types.Delivery{DeliveryID: id, EscalationID: item.ID, Channel: channel, ChainIndex: i}
		case err != nil:
			return err
		case (d.Status == types.DeliveryDelivered || d.Status == types.DeliveryWithdrawn) && condition == "":
			// Already live on this channel, or already aged off onto a stale
			// channel. An aging handoff that is still pending can leave the
			// parent routing or deferred; do not resend.
			return nil
		case d.Status == types.DeliveryRejected:
			rejected = true
			continue
		case d.Status == types.DeliveryFailed && condition == "":
			continue
		}
		if d.NextRetryAt != nil && e.opts.Clock.Now().Before(*d.NextRetryAt) {
			// Only a known send failure can fail over early. A failed Find
			// leaves the original send unresolved even if the home goes deaf.
			// The last retryable channel waits out its retry, so a requeued
			// chain cannot spend its rounds in consecutive ticks.
			health, ok := e.router.(interface{ Deaf(string) bool })
			if d.Status != types.DeliveryPending || !ok || !health.Deaf(channel) {
				return nil
			}
			reconcile, err := e.needsFind(ctx, d)
			if err != nil || reconcile {
				return err
			}
			// A rejected suffix is permanently unavailable for this packet.
			next := i + 1
			for ; next < len(chain); next++ {
				later, err := e.db.GetDelivery(ctx, prefix+strconv.Itoa(next))
				if errors.Is(err, store.ErrNotFound) {
					break
				}
				if err != nil {
					return err
				}
				if later.Status != types.DeliveryRejected {
					break
				}
			}
			if next == len(chain) {
				return nil
			}
			d.Status, d.NextRetryAt = types.DeliveryFailed, nil
			if err := e.db.RecordDelivery(ctx, d); err != nil {
				return err
			}
			continue
		}
		status, err := e.attemptDelivery(ctx, item, d, condition)
		var bounce *types.BounceError
		if errors.As(err, &bounce) {
			d.Attempts++
			d.NextRetryAt = nil
			return e.bounceDelivery(ctx, item, d, bounce.Missing)
		}
		if err == nil && status == types.DeliveryRejected {
			rejected = true
			continue
		}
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
	if requeued, err := e.requeueUndeliverable(ctx, current, chain); requeued || err != nil {
		return err
	}
	reason := "delivery chain exhausted"
	if rejected {
		reason = "invalid request rejected before sending. Correct the request and resubmit."
	}
	alert := AlertNotification{ID: item.ID + ":undeliverable", Condition: "undeliverable", Packet: current, Error: reason}
	if err := e.notifyChain(ctx, e.outOfBandChain(), alert); err != nil {
		return err
	}
	if _, err = e.close(ctx, item.ID, types.ClosedInfo{
		State: types.ClosedUndeliverable, Reason: reason,
	}); err != nil {
		return err
	}
	// Clear the round counter only after the close commits, so a crash in
	// between cannot restart the bounded retry schedule.
	return errors.Join(e.db.DeleteKV(ctx, requeueKey(item.ID)), e.db.DeleteKV(ctx, transientKey(item.ID)))
}

// requeueBackoff doubles from 5 minutes and is capped at one hour.
func requeueBackoff(round int) time.Duration {
	wait := 5 * time.Minute
	for range min(round, 4) {
		wait *= 2
	}
	return min(wait, time.Hour)
}

func requeueKey(id string) string   { return "undeliverable-requeue:" + id }
func transientKey(id string) string { return "undeliverable-transient:" + id }

func (e *Engine) outOfBandChain() []string {
	if chain := e.opts.Config.Alerts.OutOfBand; len(chain) > 0 {
		return chain
	}
	return e.opts.Config.Alerts.Chain
}

// requeueUndeliverable re-arms an exhausted delivery chain after the next
// wait instead of closing the escalation. It uses alerts.undeliverable_requeue
// when configured. Otherwise it backs off exponentially (capped) for as long
// as the escalation's human TTL lasts, so a transient outage never closes an
// ask early. Rejected deliveries are never re-armed. It reports false once
// the schedule is spent. The round alert is best effort: a broken alert path
// must not stop the escalation from being retried.
func (e *Engine) requeueUndeliverable(ctx context.Context, item types.Escalation, chain []string) (bool, error) {
	waits := e.opts.Config.Alerts.UndeliverableRequeue
	round := 0
	raw, err := e.db.GetKV(ctx, requeueKey(item.ID))
	switch {
	case err == nil:
		if round, err = strconv.Atoi(raw); err != nil {
			return false, fmt.Errorf("requeue round for %s: %w", item.ID, err)
		}
	case !errors.Is(err, store.ErrNotFound):
		return false, err
	}
	var wait time.Duration
	total := strconv.Itoa(len(waits))
	if len(waits) > 0 {
		if round >= len(waits) {
			return false, nil
		}
		wait, err = time.ParseDuration(waits[round])
		if err != nil || wait <= 0 {
			return false, fmt.Errorf("alerts.undeliverable_requeue[%d]: invalid duration %q", round, waits[round])
		}
	} else {
		// Only a transient outage earns open-ended retries; a permanent
		// failure or an input rejection still closes the escalation.
		if _, err := e.db.GetKV(ctx, transientKey(item.ID)); errors.Is(err, store.ErrNotFound) {
			return false, nil
		} else if err != nil {
			return false, err
		}
		wait = requeueBackoff(round)
		expires, err := e.db.ExpiresAt(ctx, item.ID)
		if err != nil {
			return false, err
		}
		if !e.opts.Clock.Now().Add(wait).Before(expires) {
			return false, nil
		}
		total = "until " + expires.UTC().Format(time.RFC3339)
	}
	retry := e.opts.Clock.Now().Add(wait)
	rearmed := false
	for i := range chain {
		d, err := e.db.GetDelivery(ctx, item.ID+":delivery:"+strconv.Itoa(i))
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return false, err
		}
		if d.Status != types.DeliveryFailed {
			continue
		}
		rearmed = true
		d.Status, d.NextRetryAt = types.DeliveryPending, &retry
		if err := e.db.RecordDelivery(ctx, d); err != nil {
			return false, err
		}
	}
	if !rearmed {
		return false, nil
	}
	if err := e.db.SetKV(ctx, requeueKey(item.ID), strconv.Itoa(round+1)); err != nil {
		return false, err
	}
	if len(waits) == 0 && round > 0 {
		// The open-ended schedule alerts once, not on every backoff round.
		return true, nil
	}
	alert := AlertNotification{
		ID: fmt.Sprintf("%s:undeliverable-requeue:%d", item.ID, round+1), Condition: "undeliverable_requeued",
		Packet: item, Error: fmt.Sprintf("delivery chain exhausted; retry %d of %s at %s",
			round+1, total, retry.UTC().Format(time.RFC3339)),
	}
	if err := e.notifyChain(ctx, e.outOfBandChain(), alert); err != nil {
		return true, fmt.Errorf("requeued %s, but its alert failed: %w", item.ID, err)
	}
	return true, nil
}

func findBackoff(attempts int) time.Duration {
	return deliveryBackoff[min(max(attempts-1, 0), len(deliveryBackoff)-1)]
}

// A pending retry can follow either a failed send or a failed Find. Only
// the latter must reconcile before replacing the original answer token.
func (e *Engine) needsFind(ctx context.Context, d types.Delivery) (bool, error) {
	if d.Status != types.DeliveryPending || d.NextRetryAt == nil {
		return d.Status == types.DeliveryUncertain || d.Status == types.DeliveryPending, nil
	}
	raw, err := e.db.GetKV(ctx, "find-attempt:"+d.DeliveryID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return raw == strconv.Itoa(d.Attempts), err
}

func (e *Engine) attemptDelivery(ctx context.Context, item types.Escalation, d types.Delivery, condition string) (types.DeliveryStatus, error) {
	channel := e.opts.Config.Channels[d.Channel]
	reconcile, err := e.needsFind(ctx, d)
	if err != nil {
		return "", err
	}
	if reconcile {
		status, err := e.reconcileDelivery(ctx, d, condition, item.Envelope.Subject)
		if err != nil || status != "" {
			return status, err
		}
	}
	var supersedes string
	if channel.IsDesk() && item.Envelope.Supersedes != "" {
		h, err := e.db.SupersededHandle(ctx, item, d.Channel)
		if err != nil {
			return "", err
		}
		supersedes = h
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
			Judged: *item.Judged, Options: channel.Options, AnswerToken: token, SupersedesHandle: supersedes,
			Notification: condition != "", CheckDuplicate: reconcile && condition == "",
		},
		AlertCondition: condition,
	})
	ctxErr := callCtx.Err()
	cancel()
	if ctx.Err() != nil {
		// Keep the durable pending row for Find on the next startup.
		return "", ctx.Err()
	}
	var bounce *types.BounceError
	switch {
	case err == nil && result.Status == types.DeliverySettled:
		d.Status = types.DeliverySettled
	case errors.As(err, &bounce) && condition == "":
		// Commit the rejected delivery, bounce judgment, and close atomically in bounceDelivery.
		return types.DeliveryRejected, bounce
	case errors.Is(err, types.ErrUncertain) || (!errors.Is(err, types.ErrTransient) && errors.Is(ctxErr, context.DeadlineExceeded)):
		// Keep pending until Find succeeds so the same token remains valid.
		// Explicit ErrTransient (such as a read-only OpenCount timeout) cannot
		// have sent a packet and must not trigger the uncertain hold or Find scan.
		d.Status = types.DeliveryPending
		return e.reconcileDelivery(ctx, d, condition, item.Envelope.Subject)
	case errors.Is(err, types.ErrRejected):
		// A provider message may contain user-supplied text. Log only the class.
		log.Printf("acdm: delivery %s on %s: %s", d.DeliveryID, d.Channel, types.ErrRejected)
		d.Status = types.DeliveryRejected
	case errors.Is(err, types.ErrTransient) && d.Attempts <= len(deliveryBackoff):
		d.Status = types.DeliveryPending
		retry := e.opts.Clock.Now().Add(deliveryBackoff[d.Attempts-1])
		d.NextRetryAt = &retry
	case errors.Is(err, types.ErrTransient):
		// Fall through the chain now; the exhausted chain is requeued for
		// the rest of the human TTL instead of closing undeliverable.
		if err := e.db.SetKV(ctx, transientKey(item.ID), "1"); err != nil {
			return "", err
		}
		d.Status = types.DeliveryFailed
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
		e.deferredBy[item.ID] = result.DeferredBy
	default:
		d.Status = types.DeliveryFailed
	}
	if d.Status == types.DeliveryDelivered {
		return d.Status, e.recordDelivered(ctx, d)
	}
	return d.Status, e.db.RecordDelivery(ctx, d)
}

func (e *Engine) bounceDelivery(ctx context.Context, item types.Escalation, d types.Delivery, missing []string) error {
	judged := types.Judged{Outcome: types.OutcomeBounce, Source: types.SourceRules}
	if item.Judged != nil {
		judged = *item.Judged
	}
	judged.Outcome = types.OutcomeBounce
	judged.Guard = "desk_structured_options"
	for _, m := range missing {
		m = strings.TrimSpace(m)
		if m != "" && !slices.ContainsFunc(judged.Missing, func(old string) bool { return strings.EqualFold(old, m) }) {
			judged.Missing = append(judged.Missing, m)
		}
	}
	judged.Decision = "Returned for structured options: " + strings.Join(judged.Missing, "; ")
	bounced, transition, err := e.db.CompleteDeliveryBounceWithCallback(ctx, d, judged, e.multicaFallback(item.Envelope))
	if err != nil {
		return err
	}
	if bounced {
		e.tryWithdraw(ctx, transition.Withdraw, cmp.Or(judged.Decision, string(types.ClosedBounced)))
		return nil
	}
	return e.route(ctx, transition.Escalation, e.opts.Config.Alerts.Chain, "bounce_loop")
}

// recordDelivered records a delivery that reached the human and starts the
// human's window then: every path to DeliveryDelivered goes through here.
func (e *Engine) recordDelivered(ctx context.Context, d types.Delivery) error {
	if ttl := e.opts.Config.Channels[d.Channel].HumanTTL(); ttl > 0 {
		return e.db.RecordDeliveryExtend(ctx, d, e.opts.Clock.Now().Add(ttl))
	}
	return e.db.RecordDelivery(ctx, d)
}

func findOptions(channel config.ChannelConfig, subject *types.Subject) map[string]any {
	options := channel.Options
	if channel.Driver == "t3" && subject != nil && (subject.Key != "" || subject.URL != "") {
		options = make(map[string]any, len(channel.Options)+2)
		maps.Copy(options, channel.Options)
		if subject.Key != "" {
			options["subject_key"] = subject.Key
		}
		if subject.URL != "" {
			options["subject_url"] = subject.URL
		}
	}
	return options
}

// reconcileDelivery returns an empty status when an uncertain attempt may be retried.
func (e *Engine) reconcileDelivery(ctx context.Context, d types.Delivery, condition string, subject *types.Subject) (types.DeliveryStatus, error) {
	callCtx, cancel := e.channelContext(ctx, d.Channel)
	defer cancel()
	channel := e.opts.Config.Channels[d.Channel]
	found, err := e.router.Find(callCtx, d.Channel, types.FindRequest{
		DeliveryID: d.DeliveryID, Options: findOptions(channel, subject),
	})
	if err == nil || errors.Is(err, types.ErrPermanent) {
		if deleteErr := e.db.DeleteKV(ctx, "find-attempt:"+d.DeliveryID); deleteErr != nil {
			return "", deleteErr
		}
	}
	if errors.Is(err, types.ErrPermanent) {
		d.Status, d.NextRetryAt = types.DeliveryFailed, nil
		return d.Status, e.db.RecordDelivery(ctx, d)
	}
	if err != nil {
		retry := e.opts.Clock.Now().Add(findBackoff(d.Attempts))
		if d.Status != types.DeliveryUncertain {
			d.Status = types.DeliveryPending
			if err := e.db.SetKV(ctx, "find-attempt:"+d.DeliveryID, strconv.Itoa(d.Attempts)); err != nil {
				return "", err
			}
		}
		d.NextRetryAt = &retry
		return d.Status, e.db.RecordDelivery(ctx, d)
	}
	if found.Handle != nil && *found.Handle != "" {
		d.Status, d.Handle, d.NextRetryAt = types.DeliveryDelivered, *found.Handle, nil
		return d.Status, e.recordDelivered(ctx, d)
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
	} else if err := e.db.SetKV(ctx, transientKey(d.EscalationID), "1"); err != nil {
		// A timeout says nothing permanent about the channel: like
		// ErrTransient, the exhausted chain is requeued until expiry.
		return "", err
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
	return e.notifyChain(ctx, e.opts.Config.Alerts.Chain, alert)
}

func (e *Engine) notifyChain(ctx context.Context, chain []string, alert AlertNotification) error {
	var all error
	for _, channel := range chain {
		if ctx.Err() != nil {
			all = errors.Join(all, ctx.Err())
			break
		}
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
			// Recovery picks up any scheduled retry.
			_ = e.withdrawDelivery(ctx, d, reason, nil)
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
		if ctx.Err() != nil {
			return errors.Join(all, ctx.Err())
		}
		item, err := e.db.GetEscalation(ctx, d.EscalationID)
		if err == nil {
			var reason string
			if item.Closed != nil {
				reason = cmp.Or(item.Closed.Reason, string(item.Closed.State))
			}
			err = e.withdrawDelivery(ctx, d, reason, &item)
		}
		all = errors.Join(all, err)
	}
	return all
}

func (e *Engine) withdrawDelivery(ctx context.Context, d types.Delivery, reason string, recovery *types.Escalation) error {
	e.withdrawMu.Lock()
	defer e.withdrawMu.Unlock()
	current, err := e.db.GetDelivery(ctx, d.DeliveryID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil || current.Status == types.DeliveryWithdrawn {
		return err
	}
	// A concurrent close or recovery may have scheduled a withdrawal retry since
	// the caller selected this row. Only skip when a handle is already known
	// (rows with an empty handle carry send-reconciliation deadlines, not
	// withdrawal backoff, and must reconcile immediately).
	if current.Handle != "" && current.NextRetryAt != nil && e.opts.Clock.Now().Before(*current.NextRetryAt) {
		return nil
	}
	// A retry with a handle belongs to withdrawal. Earlier attempts (including
	// an uncertain send awaiting Find) count against the send budget only.
	attempt := 1
	if current.Handle != "" && current.NextRetryAt != nil {
		attempt += current.Attempts
	}
	channel := e.opts.Config.Channels[current.Channel]
	find := recovery != nil && current.Handle == ""
	if find {
		reconcile, err := e.needsFind(ctx, current)
		if err != nil {
			return err
		}
		find = current.NextRetryAt == nil || reconcile
	}
	if find {
		key := "withdraw-find-after:" + current.DeliveryID
		raw, err := e.db.GetKV(ctx, key)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if after, err := time.Parse(time.RFC3339Nano, raw); err == nil && e.opts.Clock.Now().Before(after) {
			return nil
		}
		callCtx, cancel := e.channelContext(ctx, current.Channel)
		result, err := e.router.Find(callCtx, current.Channel, types.FindRequest{
			DeliveryID: current.DeliveryID, Options: findOptions(channel, recovery.Envelope.Subject),
		})
		cancel()
		if err != nil {
			after := e.opts.Clock.Now().Add(findBackoff(current.Attempts))
			if saveErr := e.db.SetKV(ctx, key, after.UTC().Format(time.RFC3339Nano)); saveErr != nil {
				return errors.Join(err, saveErr)
			}
			return err
		}
		if err := e.db.DeleteKV(ctx, key); err != nil {
			return err
		}
		if result.Handle != nil {
			current.Handle = *result.Handle
		}
	}
	if current.Handle != "" {
		req := types.WithdrawRequest{Handle: current.Handle, Reason: reason, Options: channel.Options, DeliveryID: current.DeliveryID}
		if channel.IsDesk() {
			item, err := e.db.GetEscalation(ctx, current.EscalationID)
			if err != nil {
				return err
			}
			if c := item.Closed; c != nil && c.SupersededBy != "" {
				// Give Desk the opportunity to replace the open thread atomically.
				// If routing is deferred or falls back, resume ordinary cleanup.
				next, err := e.db.GetEscalation(ctx, c.SupersededBy)
				if err != nil {
					return err
				}
				if next.State == types.StateReceived || next.State == types.StateRouting {
					return nil
				}
				replacements, err := e.db.ListDeliveries(ctx, next.ID)
				if err != nil {
					return err
				}
				for _, replacement := range replacements {
					if replacement.Channel == current.Channel && replacement.Status == types.DeliveryDelivered {
						return e.db.MarkDeliveryWithdrawn(ctx, current.DeliveryID)
					}
				}
			}
			if c := item.Closed; c != nil && c.State == types.ClosedResolved && c.DeliveryID != "" && !e.opts.Config.Channels[c.Surface].IsDesk() {
				source, err := e.db.GetDelivery(ctx, c.DeliveryID)
				if err != nil {
					return err
				}
				evidence := strings.TrimSpace(source.URL)
				if evidence == "" && strings.TrimSpace(source.Handle) != "" {
					evidence = cmp.Or(e.opts.Config.Channels[source.Channel].Driver, source.Channel) + ":" + source.Handle
				}
				answer := strings.TrimSpace(c.Text)
				if choice := strings.TrimSpace(c.Choice); choice != "" && choice != answer {
					answer = strings.TrimSpace(choice + "\n" + answer)
				}
				if evidence != "" {
					req.Relay = &types.RelayRequest{Answer: answer, Evidence: evidence}
				}
			}
		}
		callCtx, cancel := e.channelContext(ctx, current.Channel)
		err = e.router.Withdraw(callCtx, current.Channel, req)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return e.withdrawalFailed(ctx, current, attempt, err)
		}
	}
	return e.db.MarkDeliveryWithdrawn(ctx, current.DeliveryID)
}

func (e *Engine) withdrawalFailed(ctx context.Context, d types.Delivery, attempt int, cause error) error {
	permanent := errors.Is(cause, types.ErrPermanent)
	if !permanent && attempt < maxWithdrawalAttempts {
		delay := time.Hour
		if attempt <= len(deliveryBackoff) {
			delay = deliveryBackoff[attempt-1]
		}
		retry := e.opts.Clock.Now().Add(delay)
		return e.db.RecordWithdrawalFailure(ctx, d, attempt, &retry)
	}
	if err := e.db.RecordWithdrawalFailure(ctx, d, attempt, nil); err != nil {
		return err
	}
	// Driver errors may include user-supplied text. Log only the failure class.
	reason := "retry limit reached"
	if permanent {
		reason = types.ErrPermanent.Error()
	}
	log.Printf("acdm: stopping withdrawal of %s on %s after %d attempt(s): %s", d.DeliveryID, d.Channel, attempt, reason)
	return nil
}
