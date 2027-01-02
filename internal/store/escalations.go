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
	"github.com/Git-on-my-level/agent-condom/internal/policy"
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
	Precedent  *types.Precedent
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
// receipt. The envelope deadline is the agent's advisory wait, never the
// human's: the escalation expires no sooner than minHumanTTL after intake.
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
		_, err = tx.ExecContext(ctx, `INSERT INTO escalations
			(id,idempotency_key,project,mode,envelope_json,canonical_hash,state,created_at,updated_at,
			subject_key,asker_id,deadline,expires_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			id, envelope.IdempotencyKey, envelope.Project, config.ResolveMode(override, configuredMode),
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
		if envelope.Supersedes == "" {
			return nil
		}
		old, err := scanEscalation(tx.QueryRowContext(ctx, "SELECT "+escalationColumns+`
			FROM escalations WHERE project=? AND id<>? AND (id=? OR idempotency_key=?)
			ORDER BY id=? DESC LIMIT 1`,
			envelope.Project, id, envelope.Supersedes, envelope.Supersedes, envelope.Supersedes))
		if errors.Is(err, sql.ErrNoRows) || (err == nil && old.Closed != nil) {
			return nil
		}
		if err != nil {
			return err
		}
		closed, err := closeTx(ctx, tx, old, types.ClosedInfo{
			State: types.ClosedWithdrawn, Reason: "superseded by " + id, SupersededBy: id, ClosedAt: now,
		}, nil)
		result.Withdraw = closed.Withdraw
		return err
	})
	if err != nil {
		return IntakeResult{}, err
	}
	return result, nil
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
		WHERE state<>'closed' AND expires_at<=?
        AND json_extract(CAST(judged_json AS TEXT),'$.duplicate_of') IS NULL
        AND NOT (state='received' AND coalesce(json_extract(CAST(judged_json AS TEXT),'$.outcome'),'')='hold') ORDER BY expires_at, rowid`, stamp(s.clock.Now()))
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
		SET judged_json=?, judged_at=?, updated_at=? WHERE id=? AND state='received' AND (judged_json IS NULL OR json_extract(CAST(judged_json AS TEXT),'$.outcome')='hold')`,
		body, now, now, id))
}

// CompleteDeliveryBounce atomically records a rejected delivery, updates the
// escalation's judgment with the bounce reasons, and either closes the
// escalation as bounced (when under the 24h bounce cap) or leaves it open in
// routing state so the caller routes a bounce-loop alert.
func (s *Store) CompleteDeliveryBounce(ctx context.Context, d types.Delivery, judged types.Judged) (bounced bool, result Transition, err error) {
	return s.CompleteDeliveryBounceWithCallback(ctx, d, judged, nil)
}

// CompleteDeliveryBounceWithCallback is CompleteDeliveryBounce with an optional
// fallback callback applied only to the queued callback snapshot when closed.
func (s *Store) CompleteDeliveryBounceWithCallback(ctx context.Context, d types.Delivery, judged types.Judged, fallback *types.CallbackSpec) (bounced bool, result Transition, err error) {
	err = transact(ctx, s.db, func(tx *sql.Tx) error {
		now := s.clock.Now().UTC()
		d.Status = types.DeliveryRejected
		if err := requireRow(tx.ExecContext(ctx, `UPDATE deliveries SET status=?,handle=?,url=?,attempts=?,next_retry_at=?,updated_at=?
			WHERE delivery_id=? AND escalation_id=?`,
			d.Status, d.Handle, d.URL, d.Attempts, nullableStamp(d.NextRetryAt), stamp(now), d.DeliveryID, d.EscalationID)); err != nil {
			return err
		}
		e, err := getEscalation(ctx, tx, d.EscalationID)
		if err != nil {
			return err
		}
		if e.Closed != nil {
			return &AlreadyClosedError{Closed: *e.Closed}
		}
		body, err := json.Marshal(judged)
		if err != nil {
			return err
		}
		at := stamp(now)
		if err := requireRow(tx.ExecContext(ctx, `UPDATE escalations
			SET judged_json=?, judged_at=coalesce(judged_at, ?), updated_at=? WHERE id=? AND state<>'closed'`,
			body, at, at, e.ID)); err != nil {
			return err
		}
		e.Judged = &judged
		count, err := recentBouncesTx(ctx, tx, e.Envelope, now)
		if err != nil {
			return err
		}
		if count < 2 {
			bounced = true
			if fallback != nil && (e.Envelope.Callback == nil || e.Envelope.Callback.Type == types.CallbackWait) {
				// Only the queued callback snapshot changes. Keep the original intake intact.
				e.Envelope.Callback = fallback
			}
			result, err = closeTx(ctx, tx, e, types.ClosedInfo{
				State: types.ClosedBounced, Text: judged.Decision, ClosedAt: now,
			}, nil)
			return err
		}
		result = Transition{Escalation: e}
		return nil
	})
	return bounced, result, err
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
	return recentBouncesTx(ctx, s.db, e, s.clock.Now())
}

type queryRower interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func recentBouncesTx(ctx context.Context, q queryRower, e types.Envelope, now time.Time) (int, error) {
	if e.Asker == nil || e.Asker.ID == "" || e.Subject == nil || e.Subject.Key == "" {
		return 0, nil
	}
	var n int
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM escalations
		WHERE project=? AND subject_key=? AND asker_id=? AND closed_at>? AND closed_at<=?
		AND json_extract(closed_json,'$.state')='bounced'`,
		e.Project, e.Subject.Key, e.Asker.ID, stamp(now.Add(-24*time.Hour)), stamp(now)).Scan(&n)
	return n, err
}

// CloseEscalation handles non-human terminals. Human answers must use
// ResolveEscalation so token validation and the first-answer check are atomic.
func (s *Store) CloseEscalation(ctx context.Context, id string, closed types.ClosedInfo) (Transition, error) {
	return s.CloseWithCallback(ctx, id, closed, nil)
}

// CloseWithCallback closes an escalation like CloseEscalation, applying
// fallback only to the queued callback snapshot when no explicit callback is set.
func (s *Store) CloseWithCallback(ctx context.Context, id string, closed types.ClosedInfo, fallback *types.CallbackSpec) (Transition, error) {
	switch closed.State {
	case types.ClosedChore, types.ClosedDuplicate, types.ClosedAutoAnswered, types.ClosedBounced, types.ClosedWithdrawn, types.ClosedExpired,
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
		if fallback != nil && (e.Envelope.Callback == nil || e.Envelope.Callback.Type == types.CallbackWait) {
			// Only the queued callback snapshot changes. Keep the original intake intact.
			e.Envelope.Callback = fallback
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
	AllowOneTime bool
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
func (s *Store) ResolvePeerAnswer(ctx context.Context, answer types.PendingAnswer) (Transition, error) {
	return s.resolveEscalation(ctx, answer.EscalationID, Resolution{
		Choice: answer.Choice, Text: answer.Text, By: answer.By,
		Remember: answer.Remember, RememberDays: answer.RememberDays, AllowOneTime: answer.AllowOneTime,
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
		if err := validateAnswerAttribution(e.Envelope, answer.By); err != nil {
			return err
		}
		now := s.clock.Now().UTC()
		closed := types.ClosedInfo{
			State: types.ClosedResolved, Choice: answer.Choice, Text: answer.Text, By: answer.By,
			Surface: d.Channel, DeliveryID: d.DeliveryID, ClosedAt: now,
		}
		if returned(e, &closed) {
			result, err = closeTx(ctx, tx, e, closed, nil)
			return err
		}
		var precedent *types.Precedent
		if rule := strings.TrimSpace(answer.Remember); rule != "" {
			days := answer.RememberDays
			isAuto := rule == types.RememberAuto
			words := verbatimAnswer(answer)
			if isAuto {
				// A classless precedent matches every later request, so an
				// automatic one would leak this question into unrelated
				// judge prompts. Record it only when classes scope it and it
				// is neither a secret nor a one-time tactical approval.
				if e.Judged == nil || len(e.Judged.Classes) == 0 ||
					policy.ValidatePrecedentWrite(words, e.Envelope.Question, words, false) != nil {
					rule = ""
				} else {
					rule = autoPrecedentText(e, answer)
				}
				if days == 0 {
					days = types.AutoRememberDays
				}
			} else if err := policy.ValidatePrecedentWrite(rule, e.Envelope.Question, words, answer.AllowOneTime); err != nil {
				return err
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
				status := "in_force"
				if isAuto {
					status = "context"
				}
				precedent = &types.Precedent{
					ID: id + ":precedent", Project: e.Project, RuleText: rule,
					Question: e.Envelope.Question, Words: words,
					Options: buildPrecedentOptions(e.Envelope, answer),
					Status:  status, SourceEscalationID: e.ID,
					CreatedBy: answer.By, CreatedAt: now, ExpiresAt: &expires, Active: true,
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

func validateAnswerAttribution(envelope types.Envelope, by string) error {
	if envelope.ApprovalRequirement != "" && strings.TrimSpace(by) == "" {
		return ErrAnswerAttribution
	}
	return nil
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
	case types.ClosedChore, types.ClosedDuplicate, types.ClosedAutoAnswered, types.ClosedBounced, types.ClosedResolved, types.ClosedExpired, types.ClosedUndeliverable:
		if err := enqueueCallback(ctx, tx, e, types.CallbackPhaseClosed, nil, closed.ClosedAt); err != nil {
			return Transition{}, err
		}
	}
	if precedent != nil {
		if err := insertPrecedent(ctx, tx, *precedent); err != nil {
			return Transition{}, err
		}
	}
	withdraw, err := queryDeliveries(ctx, tx, withdrawalWhere+" AND escalation_id=? ORDER BY rowid", e.ID)
	return Transition{Escalation: e, Withdraw: withdraw, Precedent: precedent}, err
}

func verbatimAnswer(answer Resolution) string {
	text := strings.TrimSpace(answer.Text)
	choice := strings.TrimSpace(answer.Choice)
	if choice != "" && text != "" && !strings.EqualFold(choice, text) {
		return choice + ": " + text
	}
	if text != "" {
		return text
	}
	return choice
}

func buildPrecedentOptions(e types.Envelope, answer Resolution) []types.PrecedentOption {
	seen := make(map[string]bool)
	var opts []types.PrecedentOption
	choice := strings.TrimSpace(answer.Choice)
	add := func(label string, recommended bool) {
		label = strings.TrimSpace(label)
		if label == "" || seen[strings.ToLower(label)] {
			return
		}
		seen[strings.ToLower(label)] = true
		picked := choice != "" && strings.EqualFold(choice, label)
		opts = append(opts, types.PrecedentOption{Label: label, Picked: picked, Recommended: recommended})
	}
	add(e.Recommendation, true)
	if alts, ok := e.Evidence["alternatives"].([]any); ok {
		for _, alt := range alts {
			if s, ok := alt.(string); ok {
				add(s, false)
			}
		}
	}
	add(e.Default, false)
	return opts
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

// ReleaseSubscription makes a pending subscriber independently routable again.
func (s *Store) ReleaseSubscription(ctx context.Context, id string) error {
	return requireRow(s.db.ExecContext(ctx, `UPDATE escalations SET judged_json=json_remove(CAST(judged_json AS TEXT),'$.duplicate_of'),
 expires_at=max(expires_at,?) WHERE id=? AND state='received'`, stamp(s.clock.Now().Add(24*time.Hour)), id))
}
