package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

// ApplyPoll applies a trusted local driver's response to the exact active
// delivery it observed. The public answer endpoint still requires a token.
func (s *Store) ApplyPoll(ctx context.Context, observed types.Delivery, poll types.PollResult) (Transition, error) {
	return s.applyPoll(ctx, observed, poll, nil)
}

// ApplyDeskEvent shares the snapshot checks, but permits an explicit human
// correction to a decision already relayed from a sibling delivery.
func (s *Store) ApplyDeskEvent(ctx context.Context, observed types.Delivery, poll types.PollResult, event types.DeskEvent) (Transition, error) {
	return s.applyPoll(ctx, observed, poll, &event)
}

func (s *Store) applyPoll(ctx context.Context, observed types.Delivery, poll types.PollResult, event *types.DeskEvent) (Transition, error) {
	if poll.PendingFollowUp == nil && poll.ExternalClosure == "" && poll.State != types.PollDismissed &&
		(poll.State != types.PollAnswered || strings.TrimSpace(poll.Choice) == "" && strings.TrimSpace(poll.Text) == "") {
		return Transition{}, nil
	}
	var result Transition
	err := transact(ctx, s.db, func(tx *sql.Tx) error {
		e, err := getEscalation(ctx, tx, observed.EscalationID)
		if err != nil {
			return err
		}
		d, err := scanDelivery(tx.QueryRowContext(ctx, "SELECT "+deliveryColumns+" FROM deliveries WHERE delivery_id=?", observed.DeliveryID))
		if err != nil {
			return err
		}
		if d.EscalationID != e.ID || d.Channel != observed.Channel || d.Handle == "" || d.Handle != observed.Handle {
			return nil
		}
		reopenedDecide := event != nil && event.Kind == "decide" && poll.State == types.PollAnswered && poll.Desk != nil &&
			e.Closed != nil && e.Closed.DeliveryID == d.DeliveryID && e.Closed.DeskVersion > 0 && poll.Version > e.Closed.DeskVersion
		correction := (reopenedDecide || (event != nil && event.Kind == "answer.corrected" && poll.State == types.PollAnswered && poll.Desk != nil))
		if e.Closed != nil {
			if !correction || (e.Closed.State != types.ClosedResolved && e.Closed.State != types.ClosedBounced) ||
				(d.Status != types.DeliveryDelivered && d.Status != types.DeliveryWithdrawn) ||
				(e.Closed.DeliveryID == d.DeliveryID && e.Closed.DeskVersion >= poll.Version) {
				return nil
			}
		} else if d.Status != types.DeliveryDelivered {
			return nil
		}
		now := s.clock.Now().UTC()
		if poll.FallbackCallback != nil && (e.Envelope.Callback == nil || e.Envelope.Callback.Type == types.CallbackWait) {
			// Only the queued callback snapshot changes. Keep the original intake intact.
			e.Envelope.Callback = poll.FallbackCallback
		}
		if follow := poll.PendingFollowUp; follow != nil && poll.State == types.PollOpen {
			if e.Envelope.Callback == nil || e.Envelope.Callback.Type == types.CallbackWait || strings.TrimSpace(follow.Body) == "" {
				return nil
			}
			// A snapshot and its event share the thread version, even across restarts.
			version := cmp.Or(follow.Version, poll.Version)
			id := fmt.Sprintf("%s:follow_up:%d", d.DeliveryID, version)
			deliveryID := id
			if event != nil {
				deliveryID = cmp.Or(event.DeliveryID, id)
			}
			return insertCallback(ctx, tx, types.CallbackPayload{
				CallbackID: id, Phase: types.CallbackPhaseFollowUp, Event: "follow_up", Body: follow.Body,
				Version: version, DeliveryID: deliveryID, Delivery: &d, Escalation: e,
			}, now)
		}
		if poll.ExternalClosure != "" {
			result, err = closeTx(ctx, tx, e, types.ClosedInfo{
				State: types.ClosedAnsweredElsewhere, Reason: poll.ExternalClosure,
				Surface: d.Channel, DeliveryID: d.DeliveryID, ClosedAt: now,
			}, nil, nil)
			return err
		}
		if poll.State == types.PollAnswered {
			if err := validateAnswerAttribution(e.Envelope, poll.By); err != nil {
				return err
			}
			closed := types.ClosedInfo{
				Desk: poll.Desk, DeskVersion: poll.Version, State: types.ClosedResolved, Choice: poll.Choice, Text: poll.Text, By: poll.By,
				Surface: d.Channel, DeliveryID: d.DeliveryID, ClosedAt: now,
			}
			returned(e, &closed)
			if e.Closed != nil {
				// Preserve the original closure time and outbox receipt. A correction
				// gets its own idempotency key and never reopens the escalation.
				closed.ClosedAt = e.Closed.ClosedAt
				closed.RelayedFrom = e.Closed.RelayedFrom
				if e.Closed.DeliveryID != d.DeliveryID {
					closed.RelayedFrom = cmp.Or(closed.RelayedFrom, e.Closed.DeliveryID)
				}
				data, err := json.Marshal(closed)
				if err != nil {
					return err
				}
				if _, err = tx.ExecContext(ctx, "UPDATE escalations SET closed_json=?, updated_at=? WHERE id=?", data, stamp(now), e.ID); err != nil {
					return err
				}
				e.Closed, e.UpdatedAt = &closed, now
				result.Escalation = e
				if e.Envelope.Callback == nil || e.Envelope.Callback.Type == types.CallbackWait {
					return nil
				}
				return insertCallback(ctx, tx, types.CallbackPayload{
					CallbackID: fmt.Sprintf("%s:answer.corrected:%d", d.DeliveryID, event.Seq),
					Phase:      types.CallbackPhaseCorrected, Event: "answer.corrected", Version: poll.Version,
					DeliveryID: event.DeliveryID, Delivery: &d, Escalation: e,
				}, now)
			}
			result, err = closeTx(ctx, tx, e, closed, nil, nil)
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE deliveries SET status='dismissed',updated_at=? WHERE delivery_id=?", stamp(now), d.DeliveryID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE escalations SET state='parked',updated_at=? WHERE id=?
			AND NOT EXISTS (SELECT 1 FROM deliveries WHERE escalation_id=? AND status='delivered')`, stamp(now), e.ID, e.ID)
		return err
	})
	return result, err
}

// Use the option captured when routing, even after a configuration change.
func returned(e types.Escalation, c *types.ClosedInfo) bool {
	if e.Judged == nil || e.Judged.ReturnOption == "" {
		return false
	}
	opt := e.Judged.ReturnOption
	if strings.TrimSpace(c.Choice) != opt && strings.TrimSpace(c.Text) != opt {
		return false
	}
	c.State = types.ClosedBounced
	c.Choice, c.Text, c.Reason = "", opt, opt
	return true
}
