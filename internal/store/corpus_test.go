package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func TestAppendCorpusRejectsTruncationAndContentDrift(t *testing.T) {
	clock := types.NewFakeClock(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))
	corpusDir := filepath.Join(t.TempDir(), "corpus")
	s, err := Open(t.Context(), Options{Node: "node", DataDir: t.TempDir(), CorpusDir: corpusDir, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	res, err := s.CreateOrGetEscalationTTL(t.Context(), types.Envelope{
		IdempotencyKey: "corpus-drift", Project: "default", Question: "Ship?",
	}, "live", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveJudgment(t.Context(), res.Escalation.ID, types.Judged{
		Outcome: types.OutcomeAutoAnswer, Urgency: types.UrgencyAsync, Source: types.SourceRules,
	}); err != nil {
		t.Fatal(err)
	}
	corpusFile := filepath.Join(corpusDir, "2026-12-26.jsonl")
	if err := os.MkdirAll(corpusDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(corpusFile, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(t.Context(), "UPDATE escalations SET corpus_offset=100 WHERE id=?", res.Escalation.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendCorpus(t.Context()); err == nil || !strings.Contains(err.Error(), "truncated") {
		t.Fatalf("AppendCorpus truncated = %v, want truncation error", err)
	}

	if _, err := s.db.ExecContext(t.Context(), "UPDATE escalations SET corpus_offset=0 WHERE id=?", res.Escalation.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendCorpus(t.Context()); err == nil || !strings.Contains(err.Error(), "content changed") {
		t.Fatalf("AppendCorpus drifted = %v, want content changed error", err)
	}
}

func TestCorpusOnlyAppendsRecoveredDecision(t *testing.T) {
	clock := types.NewFakeClock(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))
	corpusDir := filepath.Join(t.TempDir(), "corpus")
	s, err := Open(t.Context(), Options{Node: "node", DataDir: t.TempDir(), CorpusDir: corpusDir, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	res, err := s.CreateOrGetEscalationTTL(t.Context(), types.Envelope{
		IdempotencyKey: "corpus-drift", Project: "default", Question: "Ship?",
	}, "live", time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	for _, outcome := range []types.Outcome{types.OutcomeHold, types.OutcomeAutoAnswer} {
		if err := s.SaveJudgment(t.Context(), res.Escalation.ID, types.Judged{Outcome: outcome}); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := s.AppendCorpus(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		files, err := os.ReadDir(corpusDir)
		if err != nil {
			t.Fatal(err)
		}
		if outcome == types.OutcomeHold {
			if len(files) != 0 {
				t.Fatal("hold leaked into replay corpus")
			}
			continue
		}
		if len(files) != 1 {
			t.Fatal("missing recovered receipt")
		}
		data, err := os.ReadFile(filepath.Join(corpusDir, files[0].Name()))
		if err != nil || strings.Count(string(data), "\n") != 1 || !strings.Contains(string(data), "auto_answer") {
			t.Fatalf("recovered corpus %s: %v", data, err)
		}
	}
}
