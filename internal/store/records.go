package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func (s *Store) GetKV(ctx context.Context, key string) (string, error) {
	var value string
	err := s.db.QueryRowContext(ctx, "SELECT value FROM kv WHERE key=?", key).Scan(&value)
	return value, err
}

func (s *Store) SetKV(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO kv (key,value) VALUES (?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

func (s *Store) DeleteKV(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM kv WHERE key=?", key)
	return err
}

// ReserveShadowEvaluation atomically spends a slot from the node's UTC day
// budget. All projects share the counter. An override supplies the ceiling
// applicable to that project's next evaluation.
func (s *Store) ReserveShadowEvaluation(ctx context.Context, limit int) (bool, error) {
	if limit <= 0 {
		return false, nil
	}
	key := "shadow:" + s.clock.Now().UTC().Format(time.DateOnly)
	result, err := s.db.ExecContext(ctx, `INSERT INTO kv(key,value) VALUES (?,'1')
		ON CONFLICT(key) DO UPDATE SET value=CAST(value AS INTEGER)+1
		WHERE CAST(value AS INTEGER)<?`, key, limit)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

const precedentColumns = "id,project,classes_json,rule_text,created_by,created_at,expires_at,active,meta_json"

type precedentMeta struct {
	Question           string                  `json:"question,omitempty"`
	Words              string                  `json:"words,omitempty"`
	Options            []types.PrecedentOption `json:"options,omitempty"`
	Status             string                  `json:"status,omitempty"`
	Condition          string                  `json:"condition,omitempty"`
	SurvivingExcerpts  []string                `json:"surviving_excerpts,omitempty"`
	SourceEscalationID string                  `json:"source_escalation_id,omitempty"`
}

type executor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func insertPrecedent(ctx context.Context, db executor, p types.Precedent) error {
	classes, err := json.Marshal(p.Classes)
	if err != nil {
		return err
	}
	meta, err := json.Marshal(precedentMeta{
		Question:           p.Question,
		Words:              p.Words,
		Options:            p.Options,
		Status:             p.Status,
		Condition:          p.Condition,
		SurvivingExcerpts:  p.SurvivingExcerpts,
		SourceEscalationID: p.SourceEscalationID,
	})
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, "INSERT INTO precedents ("+precedentColumns+") VALUES (?,?,?,?,?,?,?,?,?)",
		p.ID, p.Project, classes, p.RuleText, p.CreatedBy, stamp(p.CreatedAt), nullableStamp(p.ExpiresAt), p.Active, meta)
	return err
}

func (s *Store) AddPrecedent(ctx context.Context, p types.Precedent) error {
	if p.CreatedAt.IsZero() {
		p.CreatedAt = s.clock.Now().UTC()
	}
	if p.ID == "" {
		p.ID = types.NewEscalationID(s.node, p.CreatedAt)
	}
	p.Active = true
	return insertPrecedent(ctx, s.db, p)
}

func scanPrecedent(row scanner) (types.Precedent, error) {
	var p types.Precedent
	var classes, metaRaw []byte
	var created, expires scannedTime
	err := row.Scan(&p.ID, &p.Project, &classes, &p.RuleText, &p.CreatedBy, &created, &expires, &p.Active, &metaRaw)
	p.CreatedAt, p.ExpiresAt = created.time(), expires.value
	if err == nil {
		err = json.Unmarshal(classes, &p.Classes)
	}
	if err == nil && len(metaRaw) > 0 {
		var meta precedentMeta
		if err = json.Unmarshal(metaRaw, &meta); err == nil {
			p.Question = meta.Question
			p.Words = meta.Words
			p.Options = meta.Options
			p.Status = meta.Status
			p.Condition = meta.Condition
			p.SurvivingExcerpts = meta.SurvivingExcerpts
			p.SourceEscalationID = meta.SourceEscalationID
		}
	}
	return p, err
}

func (s *Store) ListPrecedents(ctx context.Context, project string) ([]types.Precedent, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+precedentColumns+` FROM precedents
		WHERE project=? OR ?='' ORDER BY created_at, rowid`, project, project)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanPrecedent)
}

// ActivePrecedents supplies project rules to the evaluator, which matches
// their classes against its policy detections.
func (s *Store) ActivePrecedents(ctx context.Context, project string) ([]types.Precedent, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+precedentColumns+` FROM precedents
		WHERE project=? AND active=1 AND (expires_at IS NULL OR expires_at>?) ORDER BY created_at, rowid`,
		project, stamp(s.clock.Now()))
	if err != nil {
		return nil, err
	}
	return collect(rows, scanPrecedent)
}

func (s *Store) ExpirePrecedent(ctx context.Context, id string) error {
	return requireRow(s.db.ExecContext(ctx, "UPDATE precedents SET active=0 WHERE id=?", id))
}

const pendingAnswerColumns = "delivery_id,owner_node,escalation_id,choice,text,by,surface,recorded_at,forwarded_at,remember,remember_days,allow_one_time"

// AddPendingAnswer keeps the first locally recorded answer for a delivery.
func (s *Store) AddPendingAnswer(ctx context.Context, a types.PendingAnswer) error {
	if a.RecordedAt.IsZero() {
		a.RecordedAt = s.clock.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, "INSERT INTO pending_answers ("+pendingAnswerColumns+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(delivery_id) DO NOTHING`, a.DeliveryID, a.OwnerNode, a.EscalationID, a.Choice, a.Text,
		a.By, a.Surface, stamp(a.RecordedAt), nullableStamp(a.ForwardedAt), a.Remember, a.RememberDays, a.AllowOneTime)
	return err
}

func scanPendingAnswer(row scanner) (types.PendingAnswer, error) {
	var a types.PendingAnswer
	var recorded, forwarded scannedTime
	err := row.Scan(&a.DeliveryID, &a.OwnerNode, &a.EscalationID, &a.Choice, &a.Text, &a.By, &a.Surface,
		&recorded, &forwarded, &a.Remember, &a.RememberDays, &a.AllowOneTime)
	a.RecordedAt, a.ForwardedAt = recorded.time(), forwarded.value
	return a, err
}

func (s *Store) GetPendingAnswer(ctx context.Context, deliveryID string) (types.PendingAnswer, error) {
	return scanPendingAnswer(s.db.QueryRowContext(ctx, "SELECT "+pendingAnswerColumns+" FROM pending_answers WHERE delivery_id=?", deliveryID))
}

func (s *Store) ListPendingAnswers(ctx context.Context, owner string) ([]types.PendingAnswer, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+pendingAnswerColumns+` FROM pending_answers
		WHERE forwarded_at IS NULL AND (owner_node=? OR ?='') ORDER BY recorded_at, rowid`, owner, owner)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanPendingAnswer)
}

func (s *Store) MarkAnswerForwarded(ctx context.Context, deliveryID string) error {
	return requireRow(s.db.ExecContext(ctx, `UPDATE pending_answers SET forwarded_at=coalesce(forwarded_at,?)
		WHERE delivery_id=?`, stamp(s.clock.Now()), deliveryID))
}
