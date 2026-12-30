package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const (
	AlertDeadCallback = "dead_callback"
	AlertJudgeOutage  = "judge_outage"
	AlertBreaker      = "breaker"
)

const alertColumns = "id,condition,active,last_alert_at,repeat_h,object_ids_json"

func upsertAlert(ctx context.Context, db executor, a types.AlertRecord) error {
	ids, err := json.Marshal(a.ObjectIDs)
	if err != nil {
		return err
	}
	if a.RepeatH <= 0 {
		a.RepeatH = 6
	}
	_, err = db.ExecContext(ctx, `INSERT INTO alerts (`+alertColumns+`) VALUES (?,?,1,NULL,?,?)
		ON CONFLICT(id) DO UPDATE SET active=1,condition=excluded.condition,repeat_h=excluded.repeat_h,
			object_ids_json=excluded.object_ids_json,last_alert_at=CASE WHEN alerts.active THEN alerts.last_alert_at END`,
		a.ID, a.Condition, a.RepeatH, ids)
	return err
}

func (s *Store) OpenAlert(ctx context.Context, a types.AlertRecord) error {
	return upsertAlert(ctx, s.db, a)
}

func scanAlert(row scanner) (types.AlertRecord, error) {
	var a types.AlertRecord
	var last scannedTime
	var ids []byte
	err := row.Scan(&a.ID, &a.Condition, &a.Active, &last, &a.RepeatH, &ids)
	a.LastAlertAt = last.value
	if err == nil {
		err = json.Unmarshal(ids, &a.ObjectIDs)
	}
	return a, err
}

func (s *Store) GetAlert(ctx context.Context, id string) (types.AlertRecord, error) {
	return scanAlert(s.db.QueryRowContext(ctx, "SELECT "+alertColumns+" FROM alerts WHERE id=?", id))
}

func (s *Store) ListAlerts(ctx context.Context) ([]types.AlertRecord, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+alertColumns+" FROM alerts ORDER BY rowid")
	if err != nil {
		return nil, err
	}
	return collect(rows, scanAlert)
}

func (s *Store) DueAlerts(ctx context.Context) ([]types.AlertRecord, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+alertColumns+" FROM alerts WHERE active=1 ORDER BY rowid")
	if err != nil {
		return nil, err
	}
	alerts, err := collect(rows, scanAlert)
	if err != nil {
		return nil, err
	}
	var due []types.AlertRecord
	now := s.clock.Now()
	for _, a := range alerts {
		if a.Condition == AlertJudgeOutage && a.LastAlertAt != nil {
			continue
		}
		if a.LastAlertAt == nil || !now.Before(a.LastAlertAt.Add(time.Duration(a.RepeatH)*time.Hour)) {
			due = append(due, a)
		}
	}
	return due, nil
}

func (s *Store) MarkAlertSent(ctx context.Context, id string) error {
	return requireRow(s.db.ExecContext(ctx, "UPDATE alerts SET last_alert_at=? WHERE id=? AND active=1", stamp(s.clock.Now()), id))
}

func clearAlert(ctx context.Context, db executor, id string) error {
	_, err := db.ExecContext(ctx, "UPDATE alerts SET active=0 WHERE id=?", id)
	return err
}

func (s *Store) ClearAlert(ctx context.Context, id string) error {
	return clearAlert(ctx, s.db, id)
}
