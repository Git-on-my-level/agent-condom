package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

type IntakeResult struct {
	Escalation types.Escalation
	Created    bool
	Withdraw   []types.Delivery
}

type Transition struct {
	Escalation types.Escalation
	Withdraw   []types.Delivery
}

const escalationColumns = `id, idempotency_key, project, mode, envelope_json, state,
	judged_json, closed_json, created_at, updated_at`

func scanEscalation(row scanner) (types.Escalation, error) {
	var e types.Escalation
	var envelope, judged, closed []byte
	var created, updated scannedTime
	err := row.Scan(&e.ID, &e.IdempotencyKey, &e.Project, &e.Mode, &envelope, &e.State,
		&judged, &closed, &created, &updated)
	if err != nil {
		return e, err
	}
	e.CreatedAt, e.UpdatedAt = created.time(), updated.time()
	if err := json.Unmarshal(envelope, &e.Envelope); err != nil {
		return e, err
	}
	if judged != nil {
		if err := json.Unmarshal(judged, &e.Judged); err != nil {
			return e, err
		}
	}
	if closed != nil {
		err = json.Unmarshal(closed, &e.Closed)
	}
	return e, err
}

func (s *Store) GetEscalation(ctx context.Context, id string) (types.Escalation, error) {
	return scanEscalation(s.db.QueryRowContext(ctx, "SELECT "+escalationColumns+" FROM escalations WHERE id=?", id))
}

// CreateOrGetEscalation intakes with the default minimum human TTL.
func (s *Store) CreateOrGetEscalation(ctx context.Context, envelope types.Envelope, configuredMode string) (IntakeResult, error) {
	return s.CreateOrGetEscalationTTL(ctx, envelope, configuredMode, config.DefaultMinHumanTTL)
}

// CreateOrGetEscalationTTL captures the mode override and supersedes the old
// head in the same transaction as intake. Retries only read the existing
// receipt. An ask that repeats an open one coalesces onto it; one that revises
// it replaces it and stays with the human if the old one was theirs. The
// envelope deadline is the agent's advisory wait, never the human's: the
// escalation expires no sooner than minHumanTTL after intake.
func (s *Store) CreateOrGetEscalationTTL(ctx context.Context, envelope types.Envelope, configuredMode string, minHumanTTL time.Duration) (IntakeResult, error) {
	if err := envelope.Validate(); err != nil {
		return IntakeResult{}, err
	}
	hash, err := envelope.CanonicalHash()
	if err != nil {
		return IntakeResult{}, err
	}
	body, err := json.Marshal(envelope)
	if err != nil {
		return IntakeResult{}, err
	}

	var result IntakeResult
	err = transact(ctx, s.db, func(tx *sql.Tx) error {
		var id, existingHash string
		err := tx.QueryRowContext(ctx, `SELECT id, canonical_hash FROM escalations
			WHERE project=? AND idempotency_key=?`, envelope.Project, envelope.IdempotencyKey).Scan(&id, &existingHash)
		switch {
		case err == nil:
			if existingHash != hash {
				return ErrIdempotencyConflict
			}
			result.Escalation, err = getEscalation(ctx, tx, id)
			return err
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		if id, existingHash, err = coalescedInto(ctx, tx, envelope.Project, envelope.IdempotencyKey); err != nil {
			return err
		} else if id != "" {
			if existingHash != hash {
				return ErrIdempotencyConflict
			}
			result.Escalation, err = getEscalation(ctx, tx, id)
			return err
		}

		var override *string
		var value string
		err = tx.QueryRowContext(ctx, "SELECT value FROM kv WHERE key=?", "mode:"+envelope.Project).Scan(&value)
		if !errors.Is(err, sql.ErrNoRows) {
			// A failed scan leaves an empty override, which resolves to shadow.
			override = &value
		}
		now := s.clock.Now().UTC()
		id = types.NewEscalationID(s.node, now)
		var subject, asker string
		if envelope.Subject != nil {
			subject = envelope.Subject.Key
		}
		if envelope.Asker != nil {
			asker = envelope.Asker.ID
		}
		expiry := now.Add(7 * 24 * time.Hour)
		if envelope.Deadline != nil {
			expiry = envelope.Deadline.Add(24 * time.Hour)
		}
		if floor := now.Add(minHumanTTL); expiry.Before(floor) {
			expiry = floor
		}
		mode := config.ResolveMode(override, configuredMode)
		old, err := livingAsk(ctx, tx, envelope)
		if err != nil {
			return err
		}
		if old != nil && old.Mode == config.ModeLive {
			// A live ask finishes live, even across a later mode switch.
			mode = config.ModeLive
			same, err := sameFacts(old.Envelope, envelope)
			if err != nil {
				return err
			}
			// A dismissed ask has no surface left, so a repeat must replace it
			// to reach the human again.
			if same && old.State != types.StateParked {
				if err := coalesce(ctx, tx, envelope, hash, old.ID, expiry); err != nil {
					return err
				}
				result.Escalation = *old
				return nil
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO escalations
			(id,idempotency_key,project,mode,envelope_json,canonical_hash,state,created_at,updated_at,
			subject_key,asker_id,deadline,expires_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			id, envelope.IdempotencyKey, envelope.Project, mode,
			body, hash, types.StateReceived, stamp(now), stamp(now), subject, asker,
			nullableStamp(envelope.Deadline), stamp(expiry))
		if err != nil {
			return err
		}
		result.Escalation, err = getEscalation(ctx, tx, id)
		if err != nil {
			return err
		}
		result.Created = true
		if old == nil {
			return nil
		}
		held, err := humanHeld(ctx, tx, *old)
		if err != nil {
			return err
		}
		if held {
			if err := setKV(ctx, tx, humanHeldKey(id), "1"); err != nil {
				return err
			}
		}
		closed, err := closeTx(ctx, tx, *old, types.ClosedInfo{
			State: types.ClosedWithdrawn, Reason: "superseded by " + id, ClosedAt: now,
		}, nil)
		result.Withdraw = closed.Withdraw
		return err
	})
	if err != nil {
		return IntakeResult{}, err
	}
	return result, nil
}

// livingAsk returns the open ask this envelope repeats or revises, or nil. An
// asker names it with supersedes. Otherwise only the same asker repeating the
// same question on the same subject counts: one subject can carry several
// different decisions, and replacing one with another would drop it.
func livingAsk(ctx context.Context, tx *sql.Tx, envelope types.Envelope) (*types.Escalation, error) {
	if target := envelope.Supersedes; target != "" {
		id, _, err := coalescedInto(ctx, tx, envelope.Project, target)
		if err != nil {
			return nil, err
		}
		if id != "" {
			target = id
		}
		old, err := scanEscalation(tx.QueryRowContext(ctx, "SELECT "+escalationColumns+`
			FROM escalations WHERE project=? AND (id=? OR idempotency_key=?)
			ORDER BY id=? DESC LIMIT 1`, envelope.Project, target, target, target))
		if errors.Is(err, sql.ErrNoRows) || (err == nil && old.Closed != nil) {
			return nil, nil
		}
		return &old, err
	}
	if envelope.Subject == nil || envelope.Subject.Key == "" || envelope.Asker == nil || envelope.Asker.ID == "" {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, "SELECT "+escalationColumns+` FROM escalations
		WHERE project=? AND subject_key=? AND asker_id=? AND mode='live' AND state<>'closed'
		ORDER BY rowid DESC`, envelope.Project, envelope.Subject.Key, envelope.Asker.ID)
	if err != nil {
		return nil, err
	}
	open, err := collect(rows, scanEscalation)
	if err != nil {
		return nil, err
	}
	for i := range open {
		// A bounce-loop alert is not a decision; its next submission is judged.
		bounced := open[i].Judged != nil && open[i].Judged.Outcome == types.OutcomeBounce
		if !bounced && open[i].Envelope.SameQuestion(envelope) {
			return &open[i], nil
		}
	}
	return nil, nil
}

func sameFacts(a, b types.Envelope) (bool, error) {
	left, err := a.FactFingerprint()
	if err != nil {
		return false, err
	}
	right, err := b.FactFingerprint()
	return left == right, err
}

func coalescedKey(project, key string) string { return "coalesced:" + project + "\n" + key }

// coalesce records the repeated submission so its retries keep returning the
// same ask after it closes. The ask stays open as long as the repeat would.
func coalesce(ctx context.Context, tx *sql.Tx, envelope types.Envelope, hash, id string, expiry time.Time) error {
	if err := setKV(ctx, tx, coalescedKey(envelope.Project, envelope.IdempotencyKey), id+" "+hash); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "UPDATE escalations SET expires_at=? WHERE id=? AND expires_at<?",
		stamp(expiry), id, stamp(expiry))
	return err
}

// coalescedInto returns the ask an earlier submission joined and the hash of
// that submission, or empty strings.
func coalescedInto(ctx context.Context, tx *sql.Tx, project, key string) (id, hash string, err error) {
	var value string
	err = tx.QueryRowContext(ctx, "SELECT value FROM kv WHERE key=?", coalescedKey(project, key)).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	id, hash, _ = strings.Cut(value, " ")
	return id, hash, err
}

func humanHeldKey(id string) string { return "human-held:" + id }

// humanHeld reports whether a live ask already belongs to a human, directly or
// through the asks it replaced.
func humanHeld(ctx context.Context, tx *sql.Tx, e types.Escalation) (bool, error) {
	if e.Mode != config.ModeLive {
		return false, nil
	}
	if e.State != types.StateReceived || (e.Judged != nil && e.Judged.Outcome == types.OutcomeEscalate) {
		return true, nil
	}
	var held bool
	err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM kv WHERE key=?)", humanHeldKey(e.ID)).Scan(&held)
	return held, err
}

// HumanHeld reports whether id replaced an open human decision, so only a
// human may settle it.
func (s *Store) HumanHeld(ctx context.Context, id string) (bool, error) {
	_, err := s.GetKV(ctx, humanHeldKey(id))
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

func getEscalation(ctx context.Context, tx *sql.Tx, id string) (types.Escalation, error) {
	return scanEscalation(tx.QueryRowContext(ctx, "SELECT "+escalationColumns+" FROM escalations WHERE id=?", id))
}

func (s *Store) WorkQueue(ctx context.Context) ([]types.Escalation, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+escalationColumns+` FROM escalations
		WHERE state IN ('received','routing','deferred')
		ORDER BY deadline IS NULL, deadline, created_at, rowid`)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanEscalation)
}

func (s *Store) Expired(ctx context.Context) ([]types.Escalation, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+escalationColumns+` FROM escalations
		WHERE state<>'closed' AND expires_at<=? ORDER BY expires_at, rowid`, stamp(s.clock.Now()))
	if err != nil {
		return nil, err
	}
	return collect(rows, scanEscalation)
}

func (s *Store) SaveJudgment(ctx context.Context, id string, judged types.Judged) error {
	body, err := json.Marshal(judged)
	if err != nil {
		return err
	}
	now := stamp(s.clock.Now())
	return requireRow(s.db.ExecContext(ctx, `UPDATE escalations
		SET judged_json=?, judged_at=?, updated_at=? WHERE id=? AND state='received' AND judged_json IS NULL`,
		body, now, now, id))
}

// ExtendExpiry moves an open escalation's expiry to until when that is later.
func (s *Store) ExtendExpiry(ctx context.Context, id string, until time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE escalations SET expires_at=?
		WHERE id=? AND state<>'closed' AND expires_at<?`, stamp(until), id, stamp(until))
	return err
}

// ExpiresAt returns the escalation's current expiry.
func (s *Store) ExpiresAt(ctx context.Context, id string) (time.Time, error) {
	var at scannedTime
	err := s.db.QueryRowContext(ctx, "SELECT expires_at FROM escalations WHERE id=?", id).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, ErrNotFound
	}
	return at.time(), err
}

func (s *Store) StartRouting(ctx context.Context, id string) error {
	return requireRow(s.db.ExecContext(ctx, `UPDATE escalations SET state='routing', updated_at=?
		WHERE id=? AND state='received'`, stamp(s.clock.Now()), id))
}

// RecentBounces counts only actual bounces. Routed loop alerts do not wake the
// asker and do not extend the bounce window.
func (s *Store) RecentBounces(ctx context.Context, e types.Envelope) (int, error) {
	if e.Asker == nil || e.Asker.ID == "" || e.Subject == nil || e.Subject.Key == "" {
		return 0, nil
	}
	now := s.clock.Now()
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM escalations
		WHERE project=? AND subject_key=? AND asker_id=? AND closed_at>? AND closed_at<=?
		AND json_extract(closed_json,'$.state')='bounced'`,
		e.Project, e.Subject.Key, e.Asker.ID, stamp(now.Add(-24*time.Hour)), stamp(now)).Scan(&n)
	return n, err
}

// CloseEscalation handles non-human terminals. Human answers must use
// ResolveEscalation so token validation and the first-answer check are atomic.
func (s *Store) CloseEscalation(ctx context.Context, id string, closed types.ClosedInfo) (Transition, error) {
	switch closed.State {
	case types.ClosedAutoAnswered, types.ClosedBounced, types.ClosedWithdrawn, types.ClosedExpired,
		types.ClosedUndeliverable, types.ClosedShadowed, types.ClosedAnsweredElsewhere:
	default:
		return Transition{}, fmt.Errorf("invalid close state %q", closed.State)
	}
	var result Transition
	err := transact(ctx, s.db, func(tx *sql.Tx) error {
		e, err := getEscalation(ctx, tx, id)
		if err != nil {
			return err
		}
		closed.ClosedAt = s.clock.Now().UTC()
		result, err = closeTx(ctx, tx, e, closed, nil)
		return err
	})
	if err != nil {
		return Transition{}, err
	}
	return result, nil
}

type Resolution struct {
	DeliveryID   string // Optional when the token alone identifies the delivery.
	Token        string
	Choice       string
	Text         string
	By           string
	Remember     string
	RememberDays int // Zero uses 90 days.
}

func (s *Store) ResolveEscalation(ctx context.Context, id string, answer Resolution) (Transition, error) {
	if answer.Token == "" {
		return Transition{}, ErrInvalidToken
	}
	return s.resolveEscalation(ctx, id, answer, func(tx *sql.Tx) (types.Delivery, error) {
		return verifyToken(ctx, tx, id, answer.DeliveryID, answer.Token)
	})
}

// ResolvePeerAnswer applies a decision from an authenticated home. The caller
// checks the home against the configured surface before entering the transaction.
func (s *Store) ResolvePeerAnswer(ctx context.Context, answer types.PendingAnswer) error {
	_, err := s.resolveEscalation(ctx, answer.EscalationID, Resolution{
		Choice: answer.Choice, Text: answer.Text, By: answer.By,
		Remember: answer.Remember, RememberDays: answer.RememberDays,
	}, func(tx *sql.Tx) (types.Delivery, error) {
		d, err := scanDelivery(tx.QueryRowContext(ctx, "SELECT "+deliveryColumns+" FROM deliveries WHERE delivery_id=?", answer.DeliveryID))
		if err != nil {
			return d, err
		}
		if d.EscalationID != answer.EscalationID || d.Channel != answer.Surface {
			return d, ErrInvalidToken
		}
		return d, nil
	})
	return err
}

func (s *Store) resolveEscalation(ctx context.Context, id string, answer Resolution, authorize func(*sql.Tx) (types.Delivery, error)) (Transition, error) {
	var result Transition
	err := transact(ctx, s.db, func(tx *sql.Tx) error {
		e, err := getEscalation(ctx, tx, id)
		if err != nil {
			return err
		}
		d, err := authorize(tx)
		if err != nil {
			return err
		}
		if e.Closed != nil {
			return &AlreadyClosedError{Closed: *e.Closed}
		}
		switch d.Status {
		case types.DeliveryPending, types.DeliveryUncertain, types.DeliveryDelivered, types.DeliveryDismissed:
		default:
			return ErrInvalidToken
		}
		if strings.TrimSpace(answer.Choice) == "" && strings.TrimSpace(answer.Text) == "" {
			return errors.New("answer choice or text is required")
		}
		now := s.clock.Now().UTC()
		closed := types.ClosedInfo{
			State: types.ClosedResolved, Choice: answer.Choice, Text: answer.Text, By: answer.By,
			Surface: d.Channel, DeliveryID: d.DeliveryID, ClosedAt: now,
		}
		var precedent *types.Precedent
		if rule := strings.TrimSpace(answer.Remember); rule != "" {
			days := answer.RememberDays
			if rule == types.RememberAuto {
				// A classless precedent matches every later request, so an
				// automatic one would leak this question into unrelated
				// judge prompts. Record it only when classes scope it.
				if e.Judged == nil || len(e.Judged.Classes) == 0 {
					rule = ""
				} else {
					rule = autoPrecedentText(e, answer)
				}
				if days == 0 {
					days = types.AutoRememberDays
				}
			}
			if days < 0 {
				return errors.New("remember days must be positive")
			}
			if days == 0 {
				days = 90
			}
			expires := now.AddDate(0, 0, days)
			if expires.Year() > 9999 || !expires.After(now) {
				return errors.New("remember expiry is out of range")
			}
			if rule != "" {
				precedent = &types.Precedent{
					ID: id + ":precedent", Project: e.Project, RuleText: rule, CreatedBy: answer.By,
					CreatedAt: now, ExpiresAt: &expires, Active: true,
				}
				if e.Judged != nil {
					precedent.Classes = e.Judged.Classes
				}
			}
		}
		result, err = closeTx(ctx, tx, e, closed, precedent)
		return err
	})
	if err != nil {
		return Transition{}, err
	}
	return result, nil
}

func closeTx(ctx context.Context, tx *sql.Tx, e types.Escalation, closed types.ClosedInfo, precedent *types.Precedent) (Transition, error) {
	if e.Closed != nil {
		return Transition{}, &AlreadyClosedError{Closed: *e.Closed}
	}
	body, err := json.Marshal(closed)
	if err != nil {
		return Transition{}, err
	}
	at := stamp(closed.ClosedAt)
	_, err = tx.ExecContext(ctx, `UPDATE escalations SET state='closed',closed_json=?,closed_at=?,updated_at=? WHERE id=?`,
		body, at, at, e.ID)
	if err != nil {
		return Transition{}, err
	}
	e.State, e.Closed, e.UpdatedAt = types.StateClosed, &closed, closed.ClosedAt
	switch closed.State {
	case types.ClosedAutoAnswered, types.ClosedBounced, types.ClosedResolved, types.ClosedExpired, types.ClosedUndeliverable:
		if err := enqueueCallback(ctx, tx, e, types.CallbackPhaseClosed, nil, closed.ClosedAt); err != nil {
			return Transition{}, err
		}
	}
	if precedent != nil {
		if err := insertPrecedent(ctx, tx, *precedent); err != nil {
			return Transition{}, err
		}
	}
	withdraw, err := listWithdrawals(ctx, tx, e.ID)
	return Transition{Escalation: e, Withdraw: withdraw}, err
}

// autoPrecedentText states what a human decided on one escalation so later
// judges can reuse it for the same kind of ask.
func autoPrecedentText(e types.Escalation, answer Resolution) string {
	question := strings.Join(strings.Fields(e.Envelope.Question), " ")
	if runes := []rune(question); len(runes) > 280 {
		question = string(runes[:280]) + "…"
	}
	decision := strings.TrimSpace(answer.Text)
	if choice := strings.TrimSpace(answer.Choice); choice != "" {
		if decision != "" {
			decision = choice + ": " + decision
		} else {
			decision = choice
		}
	}
	by := strings.TrimSpace(answer.By)
	if by == "" {
		by = "a human"
	}
	topic := ""
	if e.Judged != nil && strings.TrimSpace(e.Judged.Topic) != "" {
		topic = " (" + strings.TrimSpace(e.Judged.Topic) + ")"
	}
	return fmt.Sprintf("Context, not a standing rule: on %s%s, asked %q, %s decided %q. "+
		"Use it only for the same kind of request under the same circumstances; a time-bound or situational answer does not carry over.",
		e.ID, topic, question, by, decision)
}

// ErrNotAutoAnswered rejects reopening an escalation that was not closed
// by an auto-answer.
var ErrNotAutoAnswered = errors.New("escalation was not auto-answered")

// ReopenForHuman turns a closed auto-answer the asker cannot execute into an
// open escalation with a saved escalate judgment, so the next tick routes it
// straight to a human without judging it again. The earlier closed callback
// is retired so the human's answer can wake the asker.
func (s *Store) ReopenForHuman(ctx context.Context, id, reason string, minHumanTTL time.Duration) (types.Escalation, error) {
	var result types.Escalation
	err := transact(ctx, s.db, func(tx *sql.Tx) error {
		e, err := getEscalation(ctx, tx, id)
		if err != nil {
			return err
		}
		if e.Closed == nil || e.Closed.State != types.ClosedAutoAnswered || e.Judged == nil {
			return ErrNotAutoAnswered
		}
		judged := *e.Judged
		judged.Outcome = types.OutcomeEscalate
		judged.Guard = "cannot_execute: " + reason
		if judged.Decision == "" {
			judged.Decision = e.Closed.Text
		}
		body, err := json.Marshal(judged)
		if err != nil {
			return err
		}
		now := s.clock.Now().UTC()
		if _, err := tx.ExecContext(ctx, `UPDATE escalations SET state='received', closed_json=NULL,
			closed_at=NULL, judged_json=?, updated_at=?,
			expires_at=CASE WHEN expires_at<? THEN ? ELSE expires_at END
			WHERE id=? AND state='closed'`,
			body, stamp(now), stamp(now.Add(minHumanTTL)), stamp(now.Add(minHumanTTL)), id); err != nil {
			return err
		}
		closedID := id + ":" + string(types.CallbackPhaseClosed)
		if _, err := tx.ExecContext(ctx, "DELETE FROM callbacks WHERE callback_id=? AND status='pending'", closedID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE callbacks SET callback_id=? WHERE callback_id=?",
			closedID+":auto_answer", closedID); err != nil {
			return err
		}
		result, err = getEscalation(ctx, tx, id)
		return err
	})
	return result, err
}
