package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

type DailyReport struct {
	Date         string                    `json:"date"`
	IntakeByMode map[string]int            `json:"intake_by_mode"`
	Outcomes     map[types.ClosedState]int `json:"outcomes"`
	Withdrawals  map[string]string         `json:"withdrawals,omitempty"`
	AutoAnswers  []types.Escalation        `json:"auto_answers"`
	ShadowJudged int                       `json:"shadow_judged"`
}

// Report projects UTC intake and terminal receipts on the requested date.
func (s *Store) Report(ctx context.Context, date time.Time) (DailyReport, error) {
	day := date.UTC().Format(time.DateOnly)
	start, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return DailyReport{}, err
	}
	r := DailyReport{
		Date:         day,
		IntakeByMode: make(map[string]int),
		Outcomes:     make(map[types.ClosedState]int),
		AutoAnswers:  []types.Escalation{},
	}
	from, to := stamp(start), stamp(start.AddDate(0, 0, 1))
	err = transact(ctx, s.db, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT mode,count(*) FROM escalations
			WHERE created_at>=? AND created_at<? GROUP BY mode`, from, to)
		if err != nil {
			return err
		}
		counts, err := collect(rows, func(row scanner) (count, error) {
			var c count
			err := row.Scan(&c.key, &c.n)
			return c, err
		})
		if err != nil {
			return err
		}
		for _, c := range counts {
			r.IntakeByMode[c.key] = c.n
		}
		rows, err = tx.QueryContext(ctx, "SELECT "+escalationColumns+` FROM escalations
			WHERE closed_at>=? AND closed_at<? ORDER BY closed_at, rowid`, from, to)
		if err != nil {
			return err
		}
		closed, err := collect(rows, scanEscalation)
		if err != nil {
			return err
		}
		for _, e := range closed {
			if e.Closed == nil {
				continue
			}
			r.Outcomes[e.Closed.State]++
			if e.Closed.State == types.ClosedWithdrawn {
				if r.Withdrawals == nil {
					r.Withdrawals = make(map[string]string)
				}
				r.Withdrawals[e.ID] = e.Closed.Reason
			}
			if e.Closed.State == types.ClosedAutoAnswered {
				r.AutoAnswers = append(r.AutoAnswers, e)
			}
		}
		return tx.QueryRowContext(ctx, "SELECT coalesce((SELECT CAST(value AS INTEGER) FROM kv WHERE key=?),0)",
			"shadow:"+day).Scan(&r.ShadowJudged)
	})
	return r, err
}

type count struct {
	key string
	n   int
}

func (s *Store) Status(ctx context.Context) (types.PeerStatus, error) {
	status := types.PeerStatus{Node: s.node, Stock: make(map[types.EscalationState]int)}
	err := transact(ctx, s.db, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT state,count(*) FROM escalations WHERE state='closed' OR json_extract(CAST(judged_json AS TEXT),'$.duplicate_of') IS NULL GROUP BY state`)
		if err != nil {
			return err
		}
		counts, err := collect(rows, func(row scanner) (count, error) {
			var c count
			err := row.Scan(&c.key, &c.n)
			return c, err
		})
		if err != nil {
			return err
		}
		for _, c := range counts {
			status.Stock[types.EscalationState(c.key)] = c.n
		}
		var oldest scannedTime
		if err := tx.QueryRowContext(ctx, `SELECT min(created_at) FROM escalations WHERE state<>'closed' AND json_extract(CAST(judged_json AS TEXT),'$.duplicate_of') IS NULL`).Scan(&oldest); err != nil {
			return err
		}
		if oldest.value != nil {
			status.OldestOpenAgeSec = max(0, int64(s.clock.Now().Sub(oldest.time())/time.Second))
		}
		status.BreakerActive = status.Stock[types.StateDeferred] > 0
		return tx.QueryRowContext(ctx, "SELECT count(*) FROM callbacks WHERE status='dead'").Scan(&status.DeadCallbacks)
	})
	return status, err
}
