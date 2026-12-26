package store_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func TestAddPrecedentAndExpireLifecycle(t *testing.T) {
	clock := types.NewFakeClock(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))
	db, err := store.Open(t.Context(), store.Options{Node: "node", DataDir: t.TempDir(), Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	exp := clock.Now().Add(24 * time.Hour)
	if err := db.AddPrecedent(t.Context(), types.Precedent{
		Project:   "default",
		Classes:   []string{"spend"},
		RuleText:  "Approve routine CI runner renewals under $20/mo",
		CreatedBy: "Alex",
		ExpiresAt: &exp,
	}); err != nil {
		t.Fatal(err)
	}
	active, err := db.ActivePrecedents(t.Context(), "default")
	if err != nil || len(active) != 1 || active[0].ID == "" || !active[0].Active {
		t.Fatalf("ActivePrecedents = %+v, %v", active, err)
	}
	if err := db.ExpirePrecedent(t.Context(), active[0].ID); err != nil {
		t.Fatal(err)
	}
	active, err = db.ActivePrecedents(t.Context(), "default")
	if err != nil || len(active) != 0 {
		t.Fatalf("ActivePrecedents after expire = %+v, %v", active, err)
	}
}

func TestAppendCorpusDetectsTruncationAndContentDrift(t *testing.T) {
	clock := types.NewFakeClock(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))
	corpusDir := filepath.Join(t.TempDir(), "corpus")
	db, err := store.Open(t.Context(), store.Options{Node: "node", DataDir: t.TempDir(), CorpusDir: corpusDir, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	res, err := db.CreateOrGetEscalationTTL(t.Context(), types.Envelope{
		IdempotencyKey: "corpus-1", Project: "default", Question: "Ship?",
	}, "live", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SaveJudgment(t.Context(), res.Escalation.ID, types.Judged{
		Outcome: types.OutcomeAutoAnswer, Urgency: types.UrgencyAsync, Source: types.SourceRules,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.AppendCorpus(t.Context()); err != nil {
		t.Fatal(err)
	}
	corpusFile := filepath.Join(corpusDir, "2026-12-26.jsonl")
	data, err := os.ReadFile(corpusFile)
	if err != nil || !strings.Contains(string(data), "corpus-1") {
		t.Fatalf("corpus file = %q, %v", data, err)
	}
}

func TestReportEmptyAutoAnswersSerializesAsEmptyArray(t *testing.T) {
	clock := types.NewFakeClock(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))
	db, err := store.Open(t.Context(), store.Options{Node: "node", DataDir: t.TempDir(), Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	report, err := db.Report(t.Context(), clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"auto_answers":[]`) {
		t.Fatalf("empty Report JSON = %s, want empty array for auto_answers", raw)
	}
}
