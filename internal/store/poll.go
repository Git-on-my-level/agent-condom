package store

import (
	"context"
	"database/sql"
	"strings"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

// ApplyPoll applies a trusted local driver's response to the exact active
// delivery it observed. The public answer endpoint still requires a token.
func (s *Store) ApplyPoll(ctx context.Context, observed types.Delivery, poll types.PollResult) (Transition, error) {
	if poll.ExternalClosure == "" && poll.State != types.PollDismissed &&
		(poll.State != types.PollAnswered || strings.TrimSpace(poll.Choice) == "" && strings.TrimSpace(poll.Text) == "") {
		return Transition{}, nil
	}
	var result Transition
	err := transact(ctx, s.db, func(tx *sql.Tx) error {
		e, err := getEscalation(ctx, tx, observed.EscalationID)
		if err != nil || e.Closed != nil {
			return err
		}
		d, err := scanDelivery(tx.QueryRowContext(ctx, "SELECT "+deliveryColumns+" FROM deliveries WHERE delivery_id=?", observed.DeliveryID))
		if err != nil {
			return err
		}
		if d.EscalationID != e.ID || d.Channel != observed.Channel || d.Status != types.DeliveryDelivered ||
			d.Handle == "" || d.Handle != observed.Handle {
			return nil
		}
		now := s.clock.Now().UTC()
		if poll.ExternalClosure != "" {
			result, err = closeTx(ctx, tx, e, types.ClosedInfo{
				State: types.ClosedAnsweredElsewhere, Reason: poll.ExternalClosure,
				Surface: d.Channel, DeliveryID: d.DeliveryID, ClosedAt: now,
			}, nil)
			return err
		}
		if poll.State == types.PollAnswered {
			if err := validateAnswerAttribution(e.Envelope, poll.By); err != nil {
				return err
			}
			if poll.FallbackCallback != nil && (e.Envelope.Callback == nil || e.Envelope.Callback.Type == types.CallbackWait) {
				// Only the queued callback snapshot changes. Keep the original intake intact.
				e.Envelope.Callback = poll.FallbackCallback
			}
			closed := types.ClosedInfo{
				State: types.ClosedResolved, Choice: poll.Choice, Text: poll.Text, By: poll.By,
				Surface: d.Channel, DeliveryID: d.DeliveryID, ClosedAt: now,
			}
			returned(e, &closed)
			result, err = closeTx(ctx, tx, e, closed, nil)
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
