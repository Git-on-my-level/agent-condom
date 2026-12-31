package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

// OpenReadOnly opens an existing SQLite file without taking the daemon lock,
// migrating the schema or changing journal mode. WAL commits remain visible.
func OpenReadOnly(ctx context.Context, path string) (*sql.DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "file", Path: abs, RawQuery: "mode=ro&_pragma=busy_timeout(5000)"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

type MineReport struct {
	WindowDays       int                       `json:"window_days"`
	From             string                    `json:"from"`
	To               string                    `json:"to"`
	Project          string                    `json:"project,omitempty"`
	TotalEscalations int                       `json:"total_escalations"`
	Outcomes         map[types.Outcome]int     `json:"outcomes"`
	ClosedStates     map[types.ClosedState]int `json:"closed_states"`
	EscalationFunnel EscalationFunnel          `json:"escalation_funnel"`
	Weekly           []WeeklyBucket            `json:"weekly"`
	JudgeLatency     JudgeLatency              `json:"judge_latency"`
	TopAskers        []AskerStats              `json:"top_askers"`
	TopSubjects      []SubjectStats            `json:"top_subjects"`
	TopGuards        []CountEntry              `json:"top_guards"`
	TopJudgeErrors   []CountEntry              `json:"top_judge_errors"`
	TopPrecedents    []CountEntry              `json:"top_precedents"`
	TotalCitations   int                       `json:"total_citations"`
	UniquePrecedents int                       `json:"unique_precedents"`
	DeliveryHealth   []ChannelHealth           `json:"delivery_health"`
	StuckWithdrawals []StuckDelivery           `json:"stuck_withdrawals"`
	OpenAlerts       []AlertSummary            `json:"open_alerts"`
}

type EscalationFunnel struct {
	Total                 int     `json:"total"`
	Resolved              int     `json:"resolved"`
	Withdrawn             int     `json:"withdrawn"`
	Expired               int     `json:"expired"`
	Undeliverable         int     `json:"undeliverable"`
	AnsweredElsewhere     int     `json:"answered_elsewhere"`
	Open                  int     `json:"open"`
	ResolutionRatePct     float64 `json:"resolution_rate_pct"`
	HumanLatencyP50Sec    float64 `json:"human_latency_p50_sec"`
	HumanLatencyP90Sec    float64 `json:"human_latency_p90_sec"`
	WithdrawLatencyP50Sec float64 `json:"withdraw_latency_p50_sec"`
}

type WeeklyBucket struct {
	Week          string `json:"week"`
	Total         int    `json:"total"`
	AutoAnswer    int    `json:"auto_answer"`
	Escalate      int    `json:"escalate"`
	Bounce        int    `json:"bounce"`
	Chore         int    `json:"chore"`
	Resolved      int    `json:"resolved"`
	Withdrawn     int    `json:"withdrawn"`
	Expired       int    `json:"expired"`
	Undeliverable int    `json:"undeliverable"`
}

type JudgeLatency struct {
	Count   int     `json:"count"`
	P50Sec  float64 `json:"p50_sec"`
	P90Sec  float64 `json:"p90_sec"`
	P99Sec  float64 `json:"p99_sec"`
	MaxSec  float64 `json:"max_sec"`
	MeanSec float64 `json:"mean_sec"`
}

type AskerStats struct {
	AskerID      string `json:"asker_id"`
	Total        int    `json:"total"`
	Bounced      int    `json:"bounced"`
	Escalated    int    `json:"escalated"`
	AutoAnswered int    `json:"auto_answered"`
}

type SubjectStats struct {
	SubjectKey string `json:"subject_key"`
	Total      int    `json:"total"`
	Bounced    int    `json:"bounced"`
	Escalated  int    `json:"escalated"`
	Withdrawn  int    `json:"withdrawn"`
}

type CountEntry struct {
	Key   string `json:"key"`
	Count int    `json:"count"`
}

type ChannelHealth struct {
	Channel     string               `json:"channel"`
	Status      types.DeliveryStatus `json:"status"`
	Count       int                  `json:"count"`
	AvgAttempts float64              `json:"avg_attempts"`
	MaxAttempts int                  `json:"max_attempts"`
}

type StuckDelivery struct {
	DeliveryID   string               `json:"delivery_id"`
	EscalationID string               `json:"escalation_id"`
	Channel      string               `json:"channel"`
	Status       types.DeliveryStatus `json:"status"`
	Attempts     int                  `json:"attempts"`
	NextRetryAt  *time.Time           `json:"next_retry_at"`
}

type AlertSummary struct {
	ID          string     `json:"id"`
	Condition   string     `json:"condition"`
	LastAlertAt *time.Time `json:"last_alert_at"`
	ObjectCount int        `json:"object_count"`
}

// Mine reads one snapshot. The rolling UTC window selects asks by intake time,
// including their deliveries. Active alerts belong to the node as a whole.
func Mine(ctx context.Context, db *sql.DB, days int, project string) (MineReport, error) {
	return mineAt(ctx, db, days, project, time.Now().UTC())
}

const mineWindow = ` WHERE e.created_at BETWEEN ? AND ? AND (?='' OR e.project=?)`

func mineAt(ctx context.Context, db *sql.DB, days int, project string, now time.Time) (MineReport, error) {
	if days < 0 {
		return MineReport{}, errors.New("days must be non-negative")
	}
	r := MineReport{
		WindowDays: days, Project: project, To: stamp(now),
		Outcomes: make(map[types.Outcome]int), ClosedStates: make(map[types.ClosedState]int),
		Weekly: []WeeklyBucket{}, DeliveryHealth: []ChannelHealth{}, StuckWithdrawals: []StuckDelivery{}, OpenAlerts: []AlertSummary{},
	}
	if days > 0 {
		// Bound date arithmetic to the range of fixed-width store timestamps.
		start := now.AddDate(0, 0, -min(days, now.Year()*366))
		if start.Year() < 1 {
			start = time.Time{}
		}
		r.From = stamp(start)
	}
	stats := mineStats{
		weeks:     make(map[string]WeeklyBucket),
		askers:    make(map[string]AskerStats),
		subjects:  make(map[string]SubjectStats),
		guards:    make(map[string]int),
		failures:  make(map[string]int),
		citations: make(map[string]int),
	}
	args := []any{r.From, r.To, project, project}
	err := transact(ctx, db, func(tx *sql.Tx) error {
		if err := stats.mineAsks(ctx, tx, args, &r); err != nil {
			return fmt.Errorf("mine asks: %w", err)
		}
		if err := r.mineDeliveries(ctx, tx, args); err != nil {
			return fmt.Errorf("mine deliveries: %w", err)
		}
		return r.mineAlerts(ctx, tx)
	})
	if err != nil {
		return MineReport{}, err
	}
	// Release the WAL snapshot before sorting the samples and rankings.
	stats.finish(&r)
	return r, nil
}

type mineStats struct {
	weeks                       map[string]WeeklyBucket
	askers                      map[string]AskerStats
	subjects                    map[string]SubjectStats
	guards, failures, citations map[string]int
	judge, human, withdraw      []float64
	judgeSum                    float64
}

func (m *mineStats) mineAsks(ctx context.Context, tx *sql.Tx, args []any, r *MineReport) error {
	// Read only the decision fields used here, never envelopes, raw judge
	// output or answer text. The store binds JSON as byte slices.
	rows, err := tx.QueryContext(ctx, `SELECT e.created_at, e.judged_at, e.closed_at, e.mode, e.state,
		e.asker_id, e.subject_key,
		coalesce(json_extract(CAST(e.judged_json AS TEXT),'$.outcome'),''),
		coalesce(json_extract(CAST(e.judged_json AS TEXT),'$.guard'),''),
		coalesce(json_extract(CAST(e.judged_json AS TEXT),'$.judge_error'),''),
		json_extract(CAST(e.judged_json AS TEXT),'$.precedents_cited'),
		coalesce(json_extract(CAST(e.closed_json AS TEXT),'$.state'),'')
		FROM escalations e`+mineWindow, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var earliest time.Time
	for rows.Next() {
		var created, judged, closed scannedTime
		var mode, asker, subject, guard, failure string
		var state types.EscalationState
		var outcome types.Outcome
		var terminal types.ClosedState
		var cited []byte
		if err := rows.Scan(&created, &judged, &closed, &mode, &state, &asker, &subject,
			&outcome, &guard, &failure, &cited, &terminal); err != nil {
			return err
		}
		if r.WindowDays == 0 && (earliest.IsZero() || created.time().Before(earliest)) {
			earliest = created.time()
		}
		r.TotalEscalations++
		if outcome != "" {
			r.Outcomes[outcome]++
		}
		if terminal != "" {
			r.ClosedStates[terminal]++
		}
		if guard = strings.TrimSpace(guard); guard != "" {
			m.guards[guard]++
		}
		if message := []rune(strings.Join(strings.Fields(failure), " ")); len(message) > 0 {
			m.failures[string(message[:min(len(message), 120)])]++
		}
		if cited != nil {
			var ids []string
			if err := json.Unmarshal(cited, &ids); err != nil {
				return fmt.Errorf("read precedent IDs: %w", err)
			}
			for _, id := range ids {
				if id != "" {
					m.citations[id]++
					r.TotalCitations++
				}
			}
		}

		m.countIntake(created.time(), asker, subject, outcome, terminal)
		if judged.value != nil && !judged.time().Before(created.time()) {
			sec := judged.time().Sub(created.time()).Seconds()
			m.judge = append(m.judge, sec)
			m.judgeSum += sec
		}
		if mode == config.ModeLive && outcome == types.OutcomeEscalate {
			m.countEscalation(&r.EscalationFunnel, state, terminal, judged, closed)
		}
	}
	if !earliest.IsZero() {
		r.From = stamp(earliest)
	}
	return rows.Err()
}

func (m *mineStats) countIntake(created time.Time, asker, subject string, outcome types.Outcome, terminal types.ClosedState) {
	year, week := created.ISOWeek()
	key := fmt.Sprintf("%04d-W%02d", year, week)
	w, a, s := m.weeks[key], m.askers[asker], m.subjects[subject]
	w.Week, a.AskerID, s.SubjectKey = key, asker, subject
	w.Total++
	a.Total++
	s.Total++
	switch outcome {
	case types.OutcomeAutoAnswer:
		w.AutoAnswer++
		a.AutoAnswered++
	case types.OutcomeEscalate:
		w.Escalate++
		a.Escalated++
		s.Escalated++
	case types.OutcomeBounce:
		w.Bounce++
		a.Bounced++
		s.Bounced++
	case types.OutcomeChore:
		w.Chore++
	}
	switch terminal {
	case types.ClosedResolved:
		w.Resolved++
	case types.ClosedWithdrawn:
		w.Withdrawn++
		s.Withdrawn++
	case types.ClosedExpired:
		w.Expired++
	case types.ClosedUndeliverable:
		w.Undeliverable++
	}
	m.weeks[key] = w
	if asker != "" {
		m.askers[asker] = a
	}
	if subject != "" {
		m.subjects[subject] = s
	}
}

func (m *mineStats) countEscalation(f *EscalationFunnel, state types.EscalationState, terminal types.ClosedState, judged, closed scannedTime) {
	// Measure the wait after judgment separately from the time to judgment.
	validWait := judged.value != nil && closed.value != nil && !closed.time().Before(judged.time())
	switch terminal {
	case types.ClosedResolved:
		f.Resolved++
		if validWait {
			m.human = append(m.human, closed.time().Sub(judged.time()).Seconds())
		}
	case types.ClosedWithdrawn:
		f.Withdrawn++
		if validWait {
			m.withdraw = append(m.withdraw, closed.time().Sub(judged.time()).Seconds())
		}
	case types.ClosedExpired:
		f.Expired++
	case types.ClosedUndeliverable:
		f.Undeliverable++
	case types.ClosedAnsweredElsewhere:
		f.AnsweredElsewhere++
	default:
		if state == types.StateClosed {
			return
		}
		f.Open++
	}
	f.Total++
}

func (m *mineStats) finish(r *MineReport) {
	for _, key := range slices.Sorted(maps.Keys(m.weeks)) {
		r.Weekly = append(r.Weekly, m.weeks[key])
	}
	r.TopAskers = topMine(m.askers, 10, func(a AskerStats) int { return a.Total })
	r.TopSubjects = topMine(m.subjects, 10, func(s SubjectStats) int { return s.Total })
	r.TopGuards = topCounts(m.guards, 10)
	r.TopJudgeErrors = topCounts(m.failures, 10)
	r.TopPrecedents = topCounts(m.citations, 15)
	r.UniquePrecedents = len(m.citations)
	slices.Sort(m.judge)
	slices.Sort(m.human)
	slices.Sort(m.withdraw)
	if n := len(m.judge); n > 0 {
		r.JudgeLatency = JudgeLatency{
			Count: n, P50Sec: percentile(m.judge, 50), P90Sec: percentile(m.judge, 90),
			P99Sec: percentile(m.judge, 99), MaxSec: m.judge[n-1], MeanSec: m.judgeSum / float64(n),
		}
	}
	f := &r.EscalationFunnel
	if f.Total > 0 {
		f.ResolutionRatePct = 100 * float64(f.Resolved) / float64(f.Total)
	}
	f.HumanLatencyP50Sec = percentile(m.human, 50)
	f.HumanLatencyP90Sec = percentile(m.human, 90)
	f.WithdrawLatencyP50Sec = percentile(m.withdraw, 50)
}

// percentile uses nearest rank on sorted durations.
func percentile(sorted []float64, p int) float64 {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[(len(sorted)*p-1)/100]
}

func topMine[T any](items map[string]T, limit int, count func(T) int) []T {
	keys := slices.SortedFunc(maps.Keys(items), func(a, b string) int {
		return cmp.Or(cmp.Compare(count(items[b]), count(items[a])), cmp.Compare(a, b))
	})
	result := make([]T, min(limit, len(keys)))
	for i := range result {
		result[i] = items[keys[i]]
	}
	return result
}

func topCounts(counts map[string]int, limit int) []CountEntry {
	entries := make(map[string]CountEntry, len(counts))
	for k, n := range counts {
		entries[k] = CountEntry{Key: k, Count: n}
	}
	return topMine(entries, limit, func(e CountEntry) int { return e.Count })
}

func (r *MineReport) mineDeliveries(ctx context.Context, tx *sql.Tx, args []any) error {
	const deliveries = ` FROM deliveries d JOIN escalations e ON e.id=d.escalation_id` + mineWindow
	rows, err := tx.QueryContext(ctx, `SELECT d.channel, d.status, count(*), avg(d.attempts), max(d.attempts)`+
		deliveries+` GROUP BY d.channel, d.status ORDER BY d.channel, d.status`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var h ChannelHealth
		if err := rows.Scan(&h.Channel, &h.Status, &h.Count, &h.AvgAttempts, &h.MaxAttempts); err != nil {
			return err
		}
		r.DeliveryHealth = append(r.DeliveryHealth, h)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	stuck, err := tx.QueryContext(ctx, `SELECT d.delivery_id, d.escalation_id, d.channel, d.status, d.attempts, d.next_retry_at`+
		deliveries+` AND e.state='closed' AND d.status IN ('delivered','pending','uncertain')
		AND coalesce(json_extract(CAST(e.closed_json AS TEXT),'$.delivery_id'),'')<>d.delivery_id
		ORDER BY d.attempts DESC, d.delivery_id`, args...)
	if err != nil {
		return err
	}
	defer stuck.Close()
	for stuck.Next() {
		var d StuckDelivery
		var retry scannedTime
		if err := stuck.Scan(&d.DeliveryID, &d.EscalationID, &d.Channel, &d.Status, &d.Attempts, &retry); err != nil {
			return err
		}
		d.NextRetryAt = retry.value
		r.StuckWithdrawals = append(r.StuckWithdrawals, d)
	}
	return stuck.Err()
}

func (r *MineReport) mineAlerts(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT id, condition, last_alert_at, json_array_length(CAST(object_ids_json AS TEXT))
		FROM alerts WHERE active=1 ORDER BY id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var alert AlertSummary
		var last scannedTime
		if err := rows.Scan(&alert.ID, &alert.Condition, &last, &alert.ObjectCount); err != nil {
			return err
		}
		alert.LastAlertAt = last.value
		r.OpenAlerts = append(r.OpenAlerts, alert)
	}
	return rows.Err()
}
