package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func mineFixture(t *testing.T) (*Store, *types.FakeClock, *sql.DB) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data #?&%")
	writer := openTestStore(t, dir)
	reader, err := OpenReadOnly(t.Context(), filepath.Join(dir, "acdm.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reader.Close() })
	return writer, writer.clock.(*types.FakeClock), reader
}

func TestMineReadOnly(t *testing.T) {
	ctx := t.Context()
	missing := filepath.Join(t.TempDir(), "acdm.sqlite")
	if db, err := OpenReadOnly(ctx, missing); err == nil {
		db.Close()
		t.Fatal("opened missing database")
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("database created: %v", err)
	}
	writer, clock, reader := mineFixture(t)
	clock.Set(time.Now().Add(-time.Hour))
	var timeout int
	if err := reader.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&timeout); err != nil || timeout != 5000 {
		t.Fatalf("timeout = %d, %v", timeout, err)
	}
	if _, err := reader.ExecContext(ctx, "INSERT INTO kv VALUES ('write', 'forbidden')"); err == nil || !strings.Contains(err.Error(), "readonly") {
		t.Fatalf("write on read-only handle: %v", err)
	}
	if _, err := Mine(ctx, reader, -1, ""); err == nil {
		t.Fatal("accepted negative days")
	}
	r, err := Mine(ctx, reader, 0, "")
	if err != nil || r.TotalEscalations != 0 || r.From != "" {
		t.Fatalf("empty: %+v, %v", r, err)
	}
	body, err := json.Marshal(r)
	if err != nil || strings.Contains(string(body), "null") || strings.Contains(string(body), `"project"`) {
		t.Fatalf("empty JSON: %s, %v", body, err)
	}
	if _, err := writer.CreateOrGetEscalation(ctx, testEnvelope("after-open"), "live"); err != nil {
		t.Fatal(err)
	}
	r, err = Mine(ctx, reader, 0, "")
	if err != nil || r.TotalEscalations != 1 || len(r.Outcomes) != 0 || r.JudgeLatency.Count != 0 || r.EscalationFunnel.Total != 0 {
		t.Fatalf("unjudged WAL commit: %+v, %v", r, err)
	}
}

func TestMineLiveStore(t *testing.T) {
	ctx := t.Context()
	s, clock, db := mineFixture(t)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	first := time.Date(2025, 12, 29, 1, 0, 0, 0, time.UTC)
	retry := first.AddDate(0, 0, 11)
	var withdrawn string
	for i, tc := range []struct {
		outcome types.Outcome
		closed  types.ClosedState
		wait    int
	}{
		{types.OutcomeAutoAnswer, types.ClosedAutoAnswered, 0},
		{types.OutcomeBounce, types.ClosedBounced, 0},
		{types.OutcomeChore, types.ClosedChore, 0},
		{types.OutcomeEscalate, types.ClosedResolved, 10},
		{types.OutcomeEscalate, types.ClosedResolved, 90},
		{types.OutcomeEscalate, types.ClosedWithdrawn, 50},
		{types.OutcomeEscalate, types.ClosedExpired, 0},
		{types.OutcomeEscalate, types.ClosedUndeliverable, 0},
		{types.OutcomeEscalate, types.ClosedAnsweredElsewhere, 0},
		{types.OutcomeEscalate, "", 0},
	} {
		clock.Set(first.AddDate(0, 0, i))
		env := testEnvelope(fmt.Sprint(i))
		env.Asker = &types.Asker{ID: "worker"}
		env.Subject = &types.Subject{Key: "task"}
		in, err := s.CreateOrGetEscalation(ctx, env, "live")
		check(err)
		id := in.Escalation.ID
		j := types.Judged{Outcome: tc.outcome, Decision: "private decision"}
		switch i {
		case 0:
			j.PrecedentsCited = []string{"rule-b", "rule-a"}
		case 1:
			j.PrecedentsCited = []string{"rule-a"}
		case 3, 4:
			j.Guard, j.JudgeOutcome = "approval", types.OutcomeAutoAnswer
			j.JudgeError = []string{" timeout\n  upstream ", "timeout upstream"}[i-3]
		}
		clock.Advance(time.Duration(i+1) * time.Second)
		check(s.SaveJudgment(ctx, id, j))
		deliver := func(name string, status types.DeliveryStatus, attempts int) string {
			t.Helper()
			d := types.Delivery{DeliveryID: name, EscalationID: id, Channel: "desk", Status: status, Attempts: attempts, Handle: "private handle"}
			token, err := s.BeginDelivery(ctx, d)
			check(err)
			check(s.RecordDelivery(ctx, d))
			return token
		}
		clock.Advance(time.Duration(tc.wait) * time.Second)
		switch tc.closed {
		case types.ClosedResolved:
			token := deliver(fmt.Sprintf("winner-%d", i), types.DeliveryDelivered, 1)
			_, err := s.ResolveEscalation(ctx, id, Resolution{Token: token, Text: "private answer"})
			check(err)
		case "":
			deliver("open", types.DeliveryDelivered, 2)
		default:
			if tc.closed == types.ClosedWithdrawn {
				withdrawn = id
				deliver("storm", types.DeliveryDelivered, 1)
				deliver("pending", types.DeliveryPending, 3)
				deliver("uncertain", types.DeliveryUncertain, 4)
				deliver("failed", types.DeliveryFailed, 5)
			}
			_, err := s.CloseEscalation(ctx, id, types.ClosedInfo{State: tc.closed})
			check(err)
		}
	}
	d, err := s.GetDelivery(ctx, "storm")
	check(err)
	check(s.RecordWithdrawalFailure(ctx, d, 18, &retry))
	for _, id := range []string{"outage", "cleared"} {
		check(s.OpenAlert(ctx, types.AlertRecord{ID: id, Condition: AlertJudgeOutage, ObjectIDs: []string{"a", "b"}}))
	}
	check(s.ClearAlert(ctx, "cleared"))
	check(s.MarkAlertSent(ctx, "outage"))
	r, err := mineAt(ctx, db, 30, "default", first.AddDate(0, 0, 10))
	check(err)
	if r.TotalEscalations != 10 || r.Outcomes[types.OutcomeEscalate] != 7 || r.ClosedStates[types.ClosedResolved] != 2 ||
		r.ClosedStates[types.ClosedBounced] != 1 || r.UniquePrecedents != 2 || r.TotalCitations != 3 {
		t.Fatalf("totals: %+v", r)
	}
	wantFunnel := EscalationFunnel{Total: 7, Resolved: 2, Withdrawn: 1, Expired: 1, Undeliverable: 1, AnsweredElsewhere: 1, Open: 1,
		ResolutionRatePct: 200.0 / 7, HumanLatencyP50Sec: 10, HumanLatencyP90Sec: 90, WithdrawLatencyP50Sec: 50}
	if r.EscalationFunnel != wantFunnel || r.JudgeLatency != (JudgeLatency{Count: 10, P50Sec: 5, P90Sec: 9, P99Sec: 10, MaxSec: 10, MeanSec: 5.5}) {
		t.Fatalf("funnel %+v, judge %+v", r.EscalationFunnel, r.JudgeLatency)
	}
	if !slices.Equal(r.Weekly, []WeeklyBucket{
		{Week: "2026-W01", Total: 7, AutoAnswer: 1, Bounce: 1, Chore: 1, Escalate: 4, Resolved: 2, Withdrawn: 1, Expired: 1},
		{Week: "2026-W02", Total: 3, Escalate: 3, Undeliverable: 1},
	}) {
		t.Fatalf("weekly: %+v", r.Weekly)
	}
	if !slices.Equal(r.TopAskers, []AskerStats{{"worker", 10, 1, 7, 1}}) || !slices.Equal(r.TopSubjects, []SubjectStats{{"task", 10, 1, 7, 1}}) ||
		!slices.Equal(r.TopGuards, []CountEntry{{"approval", 2}}) || !slices.Equal(r.TopJudgeErrors, []CountEntry{{"timeout upstream", 2}}) ||
		!slices.Equal(r.TopPrecedents, []CountEntry{{"rule-a", 2}, {"rule-b", 1}}) {
		t.Fatalf("rankings: %+v", r)
	}
	if len(r.DeliveryHealth) != 4 || r.DeliveryHealth[0] != (ChannelHealth{"desk", types.DeliveryDelivered, 4, 5.5, 18}) {
		t.Fatalf("delivery health: %+v", r.DeliveryHealth)
	}
	stuck := r.StuckWithdrawals
	if len(stuck) != 3 || stuck[0].DeliveryID != "storm" || stuck[0].EscalationID != withdrawn || stuck[0].Attempts != 18 ||
		stuck[0].NextRetryAt == nil || !stuck[0].NextRetryAt.Equal(retry) || stuck[1].DeliveryID != "uncertain" || stuck[2].DeliveryID != "pending" {
		t.Fatalf("stuck withdrawals: %+v", stuck)
	}
	if len(r.OpenAlerts) != 1 || r.OpenAlerts[0].ID != "outage" || r.OpenAlerts[0].ObjectCount != 2 || r.OpenAlerts[0].LastAlertAt == nil {
		t.Fatalf("alerts: %+v", r.OpenAlerts)
	}
	body, err := json.Marshal(r)
	check(err)
	if strings.Contains(string(body), "private") || strings.Contains(string(body), "Proceed with") {
		t.Fatal("report included private receipt fields")
	}
	for _, tc := range []struct {
		days    int
		project string
	}{{2, "default"}, {0, "other"}} {
		filtered, err := mineAt(ctx, db, tc.days, tc.project, first.AddDate(0, 0, 10))
		check(err)
		if len(filtered.StuckWithdrawals) != 0 || len(filtered.OpenAlerts) != 1 || (tc.days == 2 && (filtered.TotalEscalations != 2 || len(filtered.DeliveryHealth) != 1)) ||
			(tc.project == "other" && (filtered.TotalEscalations != 0 || len(filtered.DeliveryHealth) != 0)) {
			t.Fatalf("filter %+v: %+v", tc, filtered)
		}
	}
}

func TestMineRankLimitsAndWindow(t *testing.T) {
	ctx := t.Context()
	s, clock, db := mineFixture(t)
	now := testTime
	for i := 17; i >= 0; i-- {
		clock.Set(now.AddDate(0, 0, -i))
		name := fmt.Sprintf("ask-%02d", i)
		env := testEnvelope(name)
		env.Asker, env.Subject = &types.Asker{ID: name}, &types.Subject{Key: name}
		in, err := s.CreateOrGetEscalation(ctx, env, "shadow")
		if err != nil {
			t.Fatal(err)
		}
		j := types.Judged{Outcome: types.OutcomeEscalate, Guard: name, JudgeError: name + strings.Repeat("é", 130), PrecedentsCited: []string{name}}
		if err := s.SaveJudgment(ctx, in.Escalation.ID, j); err != nil {
			t.Fatal(err)
		}
	}
	r, err := mineAt(ctx, db, 16, "", now)
	if err != nil {
		t.Fatal(err)
	}
	if r.TotalEscalations != 17 || r.EscalationFunnel.Total != 0 || r.From != stamp(now.AddDate(0, 0, -16)) || r.To != stamp(now) ||
		len(r.TopAskers) != 10 || len(r.TopSubjects) != 10 || len(r.TopGuards) != 10 || len(r.TopJudgeErrors) != 10 ||
		len(r.TopPrecedents) != 15 || r.TotalCitations != 17 || r.UniquePrecedents != 17 ||
		r.TopAskers[0].AskerID != "ask-00" || r.TopSubjects[9].SubjectKey != "ask-09" || r.TopPrecedents[14].Key != "ask-14" ||
		len([]rune(r.TopJudgeErrors[0].Key)) != 120 {
		t.Fatalf("rankings or window: %+v", r)
	}
	all, err := mineAt(ctx, db, 0, "", now.Add(-time.Nanosecond))
	if err != nil || all.TotalEscalations != 17 || all.From != stamp(now.AddDate(0, 0, -17)) {
		t.Fatalf("all time excludes future asks: %+v, %v", all, err)
	}
}
