package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const deliveryColumns = `delivery_id,escalation_id,channel,chain_index,status,handle,url,
	answer_token_hash,attempts,next_retry_at,created_at,updated_at`

func scanDelivery(row scanner) (types.Delivery, error) {
	var d types.Delivery
	var retry, created, updated scannedTime
	err := row.Scan(&d.DeliveryID, &d.EscalationID, &d.Channel, &d.ChainIndex, &d.Status,
		&d.Handle, &d.URL, &d.AnswerTokenHash, &d.Attempts, &retry, &created, &updated)
	d.NextRetryAt, d.CreatedAt, d.UpdatedAt = retry.value, created.time(), updated.time()
	return d, err
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func queryDeliveries(ctx context.Context, db queryer, where string, args ...any) ([]types.Delivery, error) {
	rows, err := db.QueryContext(ctx, "SELECT "+deliveryColumns+" FROM deliveries "+where, args...)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanDelivery)
}

func (s *Store) GetDelivery(ctx context.Context, id string) (types.Delivery, error) {
	return scanDelivery(s.db.QueryRowContext(ctx, "SELECT "+deliveryColumns+" FROM deliveries WHERE delivery_id=?", id))
}

func (s *Store) ListDeliveries(ctx context.Context, id string) ([]types.Delivery, error) {
	return queryDeliveries(ctx, s.db, "WHERE escalation_id=? ORDER BY chain_index, rowid", id)
}

func (s *Store) ActiveDeliveries(ctx context.Context) ([]types.Delivery, error) {
	return queryDeliveries(ctx, s.db, `WHERE status='delivered' AND handle<>''
		AND EXISTS (SELECT 1 FROM escalations e WHERE e.id=deliveries.escalation_id AND e.state<>'closed')
		ORDER BY rowid`)
}

func (s *Store) ActiveHandle(ctx context.Context, channel, subjectKey string) (string, error) {
	var handle string
	err := s.db.QueryRowContext(ctx, `SELECT coalesce((SELECT d.handle FROM deliveries d
		JOIN escalations e ON e.id=d.escalation_id
		WHERE d.channel=? AND e.subject_key=? AND e.state<>'closed' AND d.status='delivered' AND d.handle<>''
		ORDER BY d.rowid DESC LIMIT 1), '')`, channel, subjectKey).Scan(&handle)
	return handle, err
}

// HandleInUse reports whether another live delivery shares handle. The
// delivery being withdrawn, if named, does not count.
func (s *Store) HandleInUse(ctx context.Context, channel, handle, excludeDeliveryID string) (bool, error) {
	var inUse bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM deliveries d
		JOIN escalations e ON e.id=d.escalation_id
		WHERE d.channel=? AND d.handle=? AND d.status='delivered' AND e.state<>'closed' AND d.delivery_id<>?)`,
		channel, handle, excludeDeliveryID).Scan(&inUse)
	return inUse, err
}

// Keep alert attribution on the same rolling window and statuses as admission.
const recentSends = ` FROM deliveries d
		LEFT JOIN delivery_sends s ON s.delivery_id=d.delivery_id
		WHERE d.channel=? AND d.delivery_id<>? AND coalesce(s.started_at,d.created_at)>=?
		AND (d.status IN ('pending','uncertain','delivered','dismissed') OR d.handle<>'')`

func (s *Store) RecentSendIDs(ctx context.Context, channel string, since time.Time) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT d.delivery_id"+recentSends+" ORDER BY d.rowid", channel, "", stamp(since))
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
}

func (s *Store) SentSince(ctx context.Context, channel string, since time.Time, excludeDeliveryID string) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT count(*)`+recentSends,
		channel, excludeDeliveryID, stamp(since)).Scan(&count)
	return count, err
}

const withdrawalWhere = `WHERE status IN ('delivered','pending','uncertain')
		AND EXISTS (SELECT 1 FROM escalations e WHERE e.id=deliveries.escalation_id
			AND e.state='closed' AND coalesce(json_extract(e.closed_json,'$.delivery_id'),'')<>deliveries.delivery_id
			AND coalesce(json_extract(e.closed_json,'$.relayed_from'),'')<>deliveries.delivery_id)`

func (s *Store) ListDeferredByChannel(ctx context.Context) (map[string][]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT d.channel, d.escalation_id
		FROM deliveries d
		JOIN escalations e ON e.id = d.escalation_id
		WHERE d.status = 'deferred' AND e.state = 'deferred'
		ORDER BY d.channel, d.rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string][]string)
	for rows.Next() {
		var ch, escID string
		if err := rows.Scan(&ch, &escID); err != nil {
			return nil, err
		}
		out[ch] = append(out[ch], escID)
	}
	return out, rows.Err()
}

// PendingWithdrawals returns due cleanup work. Pending or uncertain attempts
// without a handle must be reconciled immediately even if a send-retry deadline
// is set; withdrawal backoff only applies once a handle has failed Withdraw.
func (s *Store) PendingWithdrawals(ctx context.Context) ([]types.Delivery, error) {
	return queryDeliveries(ctx, s.db, withdrawalWhere+
		" AND (handle='' OR next_retry_at IS NULL OR next_retry_at<=?) ORDER BY rowid", stamp(s.clock.Now()))
}

// MintAnswerToken produces 32 random bytes encoded as base64url, and a hash
// of that exact wire value. Only the hash belongs in SQLite.
func MintAnswerToken() (token, hash string, err error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", "", err
	}
	token = base64.RawURLEncoding.EncodeToString(raw[:])
	sum := sha256.Sum256([]byte(token))
	return token, hex.EncodeToString(sum[:]), nil
}

// BeginDelivery durably registers a delivery attempt before contacting a
// driver and returns its plaintext token for that one call.
func (s *Store) BeginDelivery(ctx context.Context, d types.Delivery) (string, error) {
	token, hash, err := MintAnswerToken()
	if err != nil {
		return "", err
	}
	now := stamp(s.clock.Now())
	err = transact(ctx, s.db, func(tx *sql.Tx) error {
		err := requireRow(tx.ExecContext(ctx, `INSERT INTO deliveries
		(`+deliveryColumns+`) SELECT ?,?,?,?,'pending','','',?,1,NULL,?,?
		WHERE EXISTS (SELECT 1 FROM escalations WHERE id=? AND state<>'closed')
		ON CONFLICT(delivery_id) DO UPDATE SET status='pending', answer_token_hash=excluded.answer_token_hash,
			attempts=deliveries.attempts+1, next_retry_at=NULL, updated_at=excluded.updated_at
		WHERE deliveries.escalation_id=excluded.escalation_id AND deliveries.channel=excluded.channel
			AND deliveries.chain_index=excluded.chain_index
			AND (deliveries.status IN ('deferred','uncertain','failed') OR
				(deliveries.status='pending' AND deliveries.next_retry_at IS NOT NULL))`,
			d.DeliveryID, d.EscalationID, d.Channel, d.ChainIndex, hash, now, now, d.EscalationID))
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO delivery_sends(delivery_id,started_at) VALUES (?,?)
			ON CONFLICT(delivery_id) DO UPDATE SET started_at=excluded.started_at`, d.DeliveryID, now)
		return err
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

func verifyToken(ctx context.Context, tx *sql.Tx, escalationID, deliveryID, token string) (types.Delivery, error) {
	if token == "" {
		return types.Delivery{}, ErrInvalidToken
	}
	where, args := "WHERE escalation_id=?", []any{escalationID}
	if deliveryID != "" {
		where += " AND delivery_id=?"
		args = append(args, deliveryID)
	}
	deliveries, err := queryDeliveries(ctx, tx, where, args...)
	if err != nil {
		return types.Delivery{}, err
	}
	sum := sha256.Sum256([]byte(token))
	candidate := hex.EncodeToString(sum[:])
	for _, d := range deliveries {
		if subtle.ConstantTimeCompare([]byte(candidate), []byte(d.AnswerTokenHash)) == 1 {
			return d, nil
		}
	}
	return types.Delivery{}, ErrInvalidToken
}

// RecordDelivery saves a driver's result, even if closure raced the delivery.
// In that case the handle is retained for withdrawal and the parent stays
// closed. The routed receipt captures the delivery before later changes.
func (s *Store) RecordDelivery(ctx context.Context, d types.Delivery) error {
	return s.recordDelivery(ctx, d, time.Time{})
}

// RecordDeliveryExtend starts the human response window in the delivery transaction.
func (s *Store) RecordDeliveryExtend(ctx context.Context, d types.Delivery, until time.Time) error {
	return s.recordDelivery(ctx, d, until)
}

func (s *Store) recordDelivery(ctx context.Context, d types.Delivery, extendUntil time.Time) error {
	return transact(ctx, s.db, func(tx *sql.Tx) error {
		now := s.clock.Now().UTC()
		var storedID string
		err := tx.QueryRowContext(ctx, `UPDATE deliveries SET status=?,handle=?,url=?,attempts=?,next_retry_at=?,updated_at=?
			WHERE delivery_id=? AND escalation_id=? RETURNING escalation_id`,
			d.Status, d.Handle, d.URL, d.Attempts, nullableStamp(d.NextRetryAt), stamp(now), d.DeliveryID, d.EscalationID).Scan(&storedID)
		if err != nil {
			return err
		}
		e, err := getEscalation(ctx, tx, storedID)
		if err != nil || e.State == types.StateClosed {
			return err
		}
		switch d.Status {
		case types.DeliverySettled:
			_, err := closeTx(ctx, tx, e, types.ClosedInfo{
				State: types.ClosedAnsweredElsewhere, Reason: "ANX ask conflict, settled elsewhere",
				DeliveryID: d.DeliveryID, Surface: d.Channel, ClosedAt: now,
			}, nil, nil)
			return err
		case types.DeliveryDelivered:
			e.State = types.StateDelivered
			if !extendUntil.IsZero() {
				if _, err := tx.ExecContext(ctx, `UPDATE escalations SET expires_at=?
					WHERE id=? AND state<>'closed' AND expires_at<?`, stamp(extendUntil), e.ID, stamp(extendUntil)); err != nil {
					return err
				}
			}
		case types.DeliveryDeferred:
			e.State = types.StateDeferred
		case types.DeliveryDismissed:
			e.State = types.StateParked
		default:
			return nil
		}
		e.UpdatedAt = now
		if _, err := tx.ExecContext(ctx, "UPDATE escalations SET state=?,updated_at=? WHERE id=?", e.State, stamp(now), e.ID); err != nil {
			return err
		}
		if d.Status == types.DeliveryDelivered && e.Envelope.Callback != nil && e.Envelope.Callback.NotifyRouted {
			d, err := scanDelivery(tx.QueryRowContext(ctx, "SELECT "+deliveryColumns+" FROM deliveries WHERE delivery_id=?", d.DeliveryID))
			if err != nil {
				return err
			}
			return enqueueCallback(ctx, tx, e, types.CallbackPhaseRouted, &d, now)
		}
		return nil
	})
}

func (s *Store) MarkDeliveryWithdrawn(ctx context.Context, id string) error {
	return requireRow(s.db.ExecContext(ctx, `UPDATE deliveries SET status='withdrawn',next_retry_at=NULL,updated_at=?
		WHERE delivery_id=?`, stamp(s.clock.Now()), id))
}

// RecordWithdrawalFailure retains a handle recovered by Find across retries.
// Keep the original delivery time for stale aging until cleanup is terminal.
func (s *Store) RecordWithdrawalFailure(ctx context.Context, d types.Delivery, attempts int, retry *time.Time) error {
	status, updated := d.Status, d.UpdatedAt
	if retry == nil {
		status, updated = types.DeliveryWithdrawn, s.clock.Now()
	}
	return requireRow(s.db.ExecContext(ctx, `UPDATE deliveries SET status=?,handle=?,attempts=?,next_retry_at=?,updated_at=?
		WHERE delivery_id=? AND status=? AND (handle='' OR handle=?)`,
		status, d.Handle, attempts, nullableStamp(retry), stamp(updated), d.DeliveryID, d.Status, d.Handle))
}

// DeliveryByHandle includes withdrawn receipts so a later human correction
// can still be correlated to the Desk ask that received the relay.
func (s *Store) DeliveryByHandle(ctx context.Context, channel, handle string) (types.Delivery, error) {
	return scanDelivery(s.db.QueryRowContext(ctx, "SELECT "+deliveryColumns+" FROM deliveries WHERE channel=? AND handle=? ORDER BY rowid DESC LIMIT 1", channel, handle))
}

// Intake closes only a previously open escalation in the same project.
// The persisted replacement ID binds that exact predecessor to this ask.
func (s *Store) SupersededHandle(ctx context.Context, e types.Escalation, channel string) (string, error) {
	var handle string
	err := s.db.QueryRowContext(ctx, `SELECT coalesce((SELECT d.handle FROM deliveries d JOIN escalations old ON old.id=d.escalation_id
 WHERE old.project=? AND (old.id=? OR old.idempotency_key=?) AND json_extract(old.closed_json,'$.superseded_by')=?
 AND d.channel=? AND d.status='delivered' AND d.handle<>'' AND d.handle NOT LIKE 'event:%' ORDER BY d.rowid DESC LIMIT 1),'')`,
		e.Project, e.Envelope.Supersedes, e.Envelope.Supersedes, e.ID, channel).Scan(&handle)
	return handle, err
}
