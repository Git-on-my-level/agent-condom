package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

type Callback struct {
	types.CallbackRecord
	Payload types.CallbackPayload
}

// The fifth failure is terminal. Four delay slots precede that failure.
var callbackBackoff = [...]time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute}

const callbackColumns = `callback_id,escalation_id,phase,status,attempts,next_retry_at,last_error,payload_json`

func enqueueCallback(ctx context.Context, tx *sql.Tx, e types.Escalation, phase types.CallbackPhase, delivery *types.Delivery, now time.Time) error {
	spec := e.Envelope.Callback
	if spec == nil || spec.Type == types.CallbackWait {
		return nil
	}
	id := e.ID + ":" + string(phase)
	return insertCallback(ctx, tx, types.CallbackPayload{CallbackID: id, Phase: phase, Escalation: e, Delivery: delivery}, now)
}

func insertCallback(ctx context.Context, tx *sql.Tx, p types.CallbackPayload, now time.Time) error {
	payload, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO callbacks (`+callbackColumns+`)
		VALUES (?,?,?,'pending',0,?,'',?) ON CONFLICT(callback_id) DO NOTHING`, p.CallbackID, p.Escalation.ID, p.Phase, stamp(now), payload)
	return err
}

func scanCallback(row scanner) (Callback, error) {
	var c Callback
	var retry scannedTime
	var payload []byte
	err := row.Scan(&c.CallbackID, &c.EscalationID, &c.Phase, &c.Status, &c.Attempts,
		&retry, &c.LastError, &payload)
	c.NextRetryAt = retry.value
	if err == nil {
		err = json.Unmarshal(payload, &c.Payload)
	}
	return c, err
}

func (s *Store) GetCallback(ctx context.Context, id string) (Callback, error) {
	return scanCallback(s.db.QueryRowContext(ctx, "SELECT "+callbackColumns+" FROM callbacks WHERE callback_id=?", id))
}

func (s *Store) ListCallbacks(ctx context.Context) ([]Callback, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+callbackColumns+" FROM callbacks ORDER BY rowid")
	if err != nil {
		return nil, err
	}
	return collect(rows, scanCallback)
}

func (s *Store) DueCallbacks(ctx context.Context) ([]Callback, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+callbackColumns+` FROM callbacks
		WHERE status='pending' AND next_retry_at<=? ORDER BY next_retry_at, rowid`, stamp(s.clock.Now()))
	if err != nil {
		return nil, err
	}
	return collect(rows, scanCallback)
}

func (s *Store) CompleteCallback(ctx context.Context, c Callback) error {
	return requireRow(s.db.ExecContext(ctx, `UPDATE callbacks SET status='done',attempts=attempts+1,
		next_retry_at=NULL,last_error='' WHERE callback_id=? AND status='pending' AND attempts=? AND next_retry_at=?`,
		c.CallbackID, c.Attempts, nullableStamp(c.NextRetryAt)))
}

// FailCallback records the retry or opens a durable dead-callback alert in the
// same transaction. A crash between this commit and notification loses neither.
func (s *Store) FailCallback(ctx context.Context, c Callback, transient bool, detail string, repeatH int) error {
	return transact(ctx, s.db, func(tx *sql.Tx) error {
		var next any
		status := types.CallbackDead
		if transient && c.Attempts < len(callbackBackoff) {
			status = types.CallbackPending
			next = stamp(s.clock.Now().Add(callbackBackoff[c.Attempts]))
		}
		if err := requireRow(tx.ExecContext(ctx, `UPDATE callbacks SET status=?,attempts=attempts+1,
			next_retry_at=?,last_error=? WHERE callback_id=? AND status='pending' AND attempts=? AND next_retry_at=?`,
			status, next, detail, c.CallbackID, c.Attempts, nullableStamp(c.NextRetryAt))); err != nil {
			return err
		}
		if status == types.CallbackDead {
			return upsertAlert(ctx, tx, types.AlertRecord{
				ID: callbackAlertID(c.CallbackID), Condition: AlertDeadCallback, RepeatH: repeatH,
				ObjectIDs: []string{c.CallbackID, c.EscalationID},
			})
		}
		return nil
	})
}

func callbackAlertID(id string) string { return "dead-callback:" + id }

func (s *Store) RetryCallback(ctx context.Context, id string) error {
	return transact(ctx, s.db, func(tx *sql.Tx) error {
		if err := requireRow(tx.ExecContext(ctx, `UPDATE callbacks SET status='pending',attempts=0,
			next_retry_at=?,last_error='' WHERE callback_id=? AND status IN ('dead','pending')`, stamp(s.clock.Now()), id)); err != nil {
			return err
		}
		return clearAlert(ctx, tx, callbackAlertID(id))
	})
}

func (s *Store) DropCallback(ctx context.Context, id string) error {
	return transact(ctx, s.db, func(tx *sql.Tx) error {
		if err := requireRow(tx.ExecContext(ctx, "DELETE FROM callbacks WHERE callback_id=?", id)); err != nil {
			return err
		}
		return clearAlert(ctx, tx, callbackAlertID(id))
	})
}
