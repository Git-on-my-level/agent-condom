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

func TestApprovalRequirementAnswers(t *testing.T) {
	for _, path := range []string{"token", "peer", "poll"} {
		for _, choice := range []string{"approve", "deny"} {
			t.Run(path+"/"+choice, func(t *testing.T) {
				s := openTestStore(t, t.TempDir())
				ctx := t.Context()
				env := testEnvelope("mandatory")
				env.ApprovalRequirement = "fresh approval before publishing"
				env.Callback = &types.CallbackSpec{Type: types.CallbackWait}
				intake, err := s.CreateOrGetEscalation(ctx, env, "live")
				if err != nil {
					t.Fatal(err)
				}
				id := intake.Escalation.ID
				d := types.Delivery{DeliveryID: "delivery", EscalationID: id, Channel: "operator"}
				token, err := s.BeginDelivery(ctx, d)
				if err != nil {
					t.Fatal(err)
				}
				d.Status, d.Handle = types.DeliveryDelivered, "handle"
				if err := s.RecordDelivery(ctx, d); err != nil {
					t.Fatal(err)
				}
				apply := func(choice, by string) error {
					switch path {
					case "token":
						_, err := s.ResolveEscalation(ctx, id, Resolution{Token: token, Choice: choice, Text: "decision", By: by})
						return err
					case "peer":
						_, err := s.ResolvePeerAnswer(ctx, types.PendingAnswer{
							EscalationID: id, DeliveryID: d.DeliveryID, Surface: d.Channel, Choice: choice, Text: "decision", By: by,
						})
						return err
					default:
						_, err := s.ApplyPoll(ctx, d, types.PollResult{
							State: types.PollAnswered, Choice: choice, Text: "decision", By: by,
							FallbackCallback: &types.CallbackSpec{Type: types.CallbackExec, Argv: []string{"callback"}},
						})
						return err
					}
				}
				for _, by := range []string{"", " \t\n"} {
					if err := apply(choice, by); err == nil {
						t.Fatal("unattributed answer accepted")
					}
					e, err := s.GetEscalation(ctx, id)
					if err != nil || e.Closed != nil || e.State != types.StateDelivered || e.Envelope.Callback.Type != types.CallbackWait {
						t.Fatalf("unattributed answer changed escalation: %+v, %v", e, err)
					}
					callbacks, err := s.ListCallbacks(ctx)
					if err != nil || len(callbacks) != 0 {
						t.Fatalf("unattributed answer queued callback: %+v, %v", callbacks, err)
					}
				}
				if _, err := s.ResolveEscalation(ctx, id, Resolution{Token: "invalid", Choice: choice, By: "member"}); !errors.Is(err, ErrInvalidToken) {
					t.Fatalf("invalid token: %v", err)
				}
				if err := apply(choice, "member"); err != nil {
					t.Fatal(err)
				}
				for _, retryChoice := range []string{choice, "replacement"} {
					err := apply(retryChoice, "another member")
					var closed *AlreadyClosedError
					if path == "poll" && err != nil || path != "poll" && !errors.As(err, &closed) {
						t.Fatalf("duplicate answer: %v", err)
					}
				}
				e, err := s.GetEscalation(ctx, id)
				if err != nil || e.Closed == nil || e.Closed.State != types.ClosedResolved || e.Closed.Choice != choice || e.Closed.By != "member" || e.Closed.Text != "decision" {
					t.Fatalf("first answer not retained: %+v, %v", e.Closed, err)
				}
				callbacks, err := s.ListCallbacks(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if path == "poll" {
					if len(callbacks) != 1 || callbacks[0].Payload.Escalation.Closed.Choice != choice || callbacks[0].Payload.Escalation.Closed.By != "member" {
						t.Fatalf("answer callback: %+v", callbacks)
					}
				} else if len(callbacks) != 0 {
					t.Fatalf("unexpected callbacks: %+v", callbacks)
				}
			})
		}
	}
}

func TestApprovalRequirementIntakeIdempotency(t *testing.T) {
	s := openTestStore(t, t.TempDir())
	ctx := t.Context()
	env := testEnvelope("mandatory-retry")
	env.ApprovalRequirement = "fresh approval before publishing"
	first, err := s.CreateOrGetEscalation(ctx, env, "live")
	if err != nil {
		t.Fatal(err)
	}
	retry, err := s.CreateOrGetEscalation(ctx, env, "live")
	if err != nil || retry.Created || retry.Escalation.ID != first.Escalation.ID || retry.Escalation.Envelope.ApprovalRequirement != env.ApprovalRequirement {
		t.Fatalf("intake retry: %+v, %v", retry, err)
	}
	changed := env
	changed.Question = "A different question?"
	if _, err := s.CreateOrGetEscalation(ctx, changed, "live"); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("changed question: %v", err)
	}
	for _, requirement := range []string{"another independent requirement", ""} {
		changed = env
		changed.ApprovalRequirement = requirement
		if _, err := s.CreateOrGetEscalation(ctx, changed, "live"); !errors.Is(err, ErrIdempotencyConflict) {
			t.Fatalf("changed approval requirement %q: %v", requirement, err)
		}
	}
}

func TestApprovalRequirementAnswerCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name      string
		path      string
		mandatory bool
		poll      types.PollResult
		state     types.EscalationState
		closed    types.ClosedState
	}{
		{name: "legacy token", path: "token", state: types.StateClosed, closed: types.ClosedResolved},
		{name: "legacy peer", path: "peer", state: types.StateClosed, closed: types.ClosedResolved},
		{name: "legacy poll", poll: types.PollResult{State: types.PollAnswered, Choice: "approve"}, state: types.StateClosed, closed: types.ClosedResolved},
		{name: "external closure", mandatory: true, poll: types.PollResult{State: types.PollAnswered, Choice: "approve", ExternalClosure: "settled elsewhere"}, state: types.StateClosed, closed: types.ClosedAnsweredElsewhere},
		{name: "cancellation", mandatory: true, poll: types.PollResult{ExternalClosure: "cancelled externally"}, state: types.StateClosed, closed: types.ClosedAnsweredElsewhere},
		{name: "dismissal", mandatory: true, poll: types.PollResult{State: types.PollDismissed, Choice: "approve"}, state: types.StateParked},
		{name: "empty answer", mandatory: true, poll: types.PollResult{State: types.PollAnswered}, state: types.StateDelivered},
		{name: "still open", mandatory: true, poll: types.PollResult{State: types.PollOpen}, state: types.StateDelivered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openTestStore(t, t.TempDir())
			ctx := t.Context()
			env := testEnvelope("compatibility")
			if tc.mandatory {
				env.ApprovalRequirement = "fresh approval before publishing"
			}
			env.Callback = &types.CallbackSpec{Type: types.CallbackExec, Argv: []string{"callback"}}
			intake, err := s.CreateOrGetEscalation(ctx, env, "live")
			if err != nil {
				t.Fatal(err)
			}
			id := intake.Escalation.ID
			d := types.Delivery{DeliveryID: "delivery", EscalationID: id, Channel: "operator"}
			token, err := s.BeginDelivery(ctx, d)
			if err != nil {
				t.Fatal(err)
			}
			d.Status, d.Handle = types.DeliveryDelivered, "handle"
			if err := s.RecordDelivery(ctx, d); err != nil {
				t.Fatal(err)
			}
			switch tc.path {
			case "token":
				_, err = s.ResolveEscalation(ctx, id, Resolution{Token: token, Choice: "approve"})
			case "peer":
				_, err = s.ResolvePeerAnswer(ctx, types.PendingAnswer{EscalationID: id, DeliveryID: d.DeliveryID, Surface: d.Channel, Choice: "approve"})
			default:
				_, err = s.ApplyPoll(ctx, d, tc.poll)
			}
			if err != nil {
				t.Fatal(err)
			}
			e, err := s.GetEscalation(ctx, id)
			if err != nil || e.State != tc.state {
				t.Fatalf("escalation state: %+v, %v", e, err)
			}
			if tc.closed == "" {
				if e.Closed != nil {
					t.Fatalf("non-decision closed escalation: %+v", e.Closed)
				}
			} else if e.Closed == nil || e.Closed.State != tc.closed || e.Closed.By != "" {
				t.Fatalf("closure: %+v", e.Closed)
			} else if tc.closed == types.ClosedResolved && e.Closed.Choice != "approve" || tc.closed != types.ClosedResolved && (e.Closed.Choice != "" || e.Closed.Text != "") {
				t.Fatalf("decision: %+v", e.Closed)
			}
			callbacks, err := s.ListCallbacks(ctx)
			wantCallbacks := 0
			if tc.closed == types.ClosedResolved {
				wantCallbacks = 1
			}
			if err != nil || len(callbacks) != wantCallbacks {
				t.Fatalf("callbacks: %+v, %v", callbacks, err)
			}
		})
	}
}
