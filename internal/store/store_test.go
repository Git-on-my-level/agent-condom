package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

var testTime = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func openTestStore(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(t.Context(), Options{
		DataDir: dir, CorpusDir: filepath.Join(dir, "corpus"), Node: "test-node", Clock: types.NewFakeClock(testTime),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func testEnvelope(key string) types.Envelope {
	return types.Envelope{IdempotencyKey: key, Project: "default", Question: "Proceed with the example?"}
}

func TestExclusiveDataDirectoryAndPragmas(t *testing.T) {
	if dir := os.Getenv("ACDM_TEST_LOCK"); dir != "" {
		_, err := Open(t.Context(), Options{DataDir: dir, Node: "other-node"})
		var typed AlreadyRunningError
		if !errors.Is(err, ErrAlreadyRunning) || !errors.As(err, &typed) || err.Error() != "already_running" {
			t.Fatalf("lock error: %v", err)
		}
		return
	}
	dir := filepath.Join(t.TempDir(), "special # ? & % characters")
	s := openTestStore(t, dir)
	var journal string
	if err := s.db.QueryRowContext(t.Context(), "PRAGMA journal_mode").Scan(&journal); err != nil || journal != "wal" {
		t.Fatalf("journal mode = %q, %v", journal, err)
	}
	for name, want := range map[string]int{"synchronous": 2, "busy_timeout": 5000, "foreign_keys": 1} {
		var actual int
		if err := s.db.QueryRowContext(t.Context(), "PRAGMA "+name).Scan(&actual); err != nil || actual != want {
			t.Fatalf("%s = %d, want %d, %v", name, actual, want, err)
		}
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestExclusiveDataDirectoryAndPragmas$")
	cmd.Env = append(os.Environ(), "ACDM_TEST_LOCK="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("second process: %v, %s", err, out)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	openTestStore(t, dir)
}

func TestConcurrentIntake(t *testing.T) {
	s := openTestStore(t, t.TempDir())
	env := testEnvelope("same-key")
	const callers = 12
	var wg sync.WaitGroup
	results := make(chan IntakeResult, callers)
	errs := make(chan error, callers)
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, err := s.CreateOrGetEscalation(t.Context(), env, "live")
			results <- result
			errs <- err
		}()
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	first := <-results
	created := 0
	if first.Created {
		created++
	}
	for result := range results {
		if result.Created {
			created++
		}
		if result.Escalation.ID != first.Escalation.ID {
			t.Fatalf("created a second escalation: %s", result.Escalation.ID)
		}
	}
	if created != 1 {
		t.Fatalf("created = %d", created)
	}
}

func TestTerminalAndRememberRollBackWithOutbox(t *testing.T) {
	s := openTestStore(t, t.TempDir())
	ctx := t.Context()
	env := testEnvelope("rollback")
	env.Callback = &types.CallbackSpec{Type: types.CallbackExec, Argv: []string{"callback"}}
	result, err := s.CreateOrGetEscalation(ctx, env, "live")
	if err != nil {
		t.Fatal(err)
	}
	id := result.Escalation.ID
	d := types.Delivery{DeliveryID: "delivery", EscalationID: id, Channel: "operator"}
	token, err := s.BeginDelivery(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	d.Status, d.Handle = types.DeliveryDelivered, "handle"
	if err := s.RecordDelivery(ctx, d); err != nil {
		t.Fatal(err)
	}
	resolution := Resolution{Token: token, Text: "Answer", Remember: "Rule"}
	for _, table := range []string{"callbacks", "precedents"} {
		_, err := s.db.ExecContext(ctx, "CREATE TRIGGER reject_insert BEFORE INSERT ON "+table+
			" BEGIN SELECT RAISE(ABORT,'injected failure'); END")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.ResolveEscalation(ctx, id, resolution); err == nil {
			t.Fatalf("expected transaction rollback after failure inserting into %s", table)
		}
		item, err := s.GetEscalation(ctx, id)
		if err != nil || item.State != types.StateDelivered || item.Closed != nil {
			t.Fatalf("terminal update survived rollback: %+v, %v", item, err)
		}
		callbacks, err := s.ListCallbacks(ctx)
		if err != nil || len(callbacks) != 0 {
			t.Fatalf("callback survived rollback: %+v, %v", callbacks, err)
		}
		if _, err := s.db.ExecContext(ctx, "DROP TRIGGER reject_insert"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.ResolveEscalation(ctx, id, resolution); err != nil {
		t.Fatal(err)
	}
	if list, err := s.ActivePrecedents(ctx, "default"); err != nil || len(list) != 1 || list[0].RuleText != "Rule" {
		t.Fatalf("precedents: %+v, %v", list, err)
	}
}

func TestCorpusRepairsInterruptedAppend(t *testing.T) {
	dir := t.TempDir()
	s := openTestStore(t, dir)
	result, err := s.CreateOrGetEscalation(t.Context(), testEnvelope("corpus"), "live")
	if err != nil {
		t.Fatal(err)
	}
	item := result.Escalation
	judged := types.Judged{
		Outcome: types.OutcomeEscalate, Urgency: types.UrgencyAsync, JudgeRaw: json.RawMessage(`{"outcome":"escalate"}`),
	}
	if err := s.SaveJudgment(t.Context(), item.ID, judged); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(t.Context(), "UPDATE escalations SET corpus_offset=0 WHERE id=?", item.ID); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "corpus", "2026-01-02.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"envelope":{`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTestStore(t, dir)
	if err := s.AppendCorpus(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Simulate a crash after fsync but before SQLite acknowledges the append.
	if _, err := s.db.ExecContext(t.Context(), "UPDATE escalations SET corpus_written=0 WHERE id=?", item.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendCorpus(t.Context()); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	var entry types.CorpusEntry
	if err != nil || bytes.Count(body, []byte{'\n'}) != 1 || json.Unmarshal(body, &entry) != nil ||
		entry.Envelope.IdempotencyKey != "corpus" || entry.Decision != types.OutcomeEscalate {
		t.Fatalf("corpus body = %s, %v", body, err)
	}
}

func TestPendingAnswerKeepsFirstAndTracksForwarding(t *testing.T) {
	s := openTestStore(t, t.TempDir())
	ctx := t.Context()
	answer := types.PendingAnswer{DeliveryID: "one", OwnerNode: "peer", EscalationID: "remote", Text: "first"}
	if err := s.AddPendingAnswer(ctx, answer); err != nil {
		t.Fatal(err)
	}
	answer.Text = "replacement"
	if err := s.AddPendingAnswer(ctx, answer); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListPendingAnswers(ctx, "peer")
	if err != nil || len(list) != 1 || list[0].Text != "first" {
		t.Fatalf("pending = %+v, %v", list, err)
	}
	if err := s.MarkAnswerForwarded(ctx, answer.DeliveryID); err != nil {
		t.Fatal(err)
	}
	list, err = s.ListPendingAnswers(ctx, "peer")
	if err != nil || len(list) != 0 {
		t.Fatalf("forwarded answer still pending: %+v, %v", list, err)
	}
	a, err := s.GetPendingAnswer(ctx, answer.DeliveryID)
	if err != nil || a.ForwardedAt == nil || !a.ForwardedAt.Equal(testTime) {
		t.Fatalf("forwarded timestamp = %+v, %v", a, err)
	}
}

func TestConcurrentShadowReservation(t *testing.T) {
	s := openTestStore(t, t.TempDir())
	ctx := context.Background()
	const limit = 3
	var wg sync.WaitGroup
	results := make(chan bool, 12)
	for range cap(results) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := s.ReserveShadowEvaluation(ctx, limit)
			if err != nil {
				t.Error(err)
			}
			results <- ok
		}()
	}
	wg.Wait()
	close(results)
	var n int
	for ok := range results {
		if ok {
			n++
		}
	}
	if n != limit {
		t.Fatalf("consumed %d slots, want %d", n, limit)
	}
}
