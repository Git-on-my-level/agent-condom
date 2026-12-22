package engine_test

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/engine"
	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func subjectPacket(key string) types.Envelope {
	env := packet(key)
	env.Subject = &types.Subject{Key: "TASK-1"}
	env.Asker = &types.Asker{ID: "agent-1", Kind: "agent"}
	env.Evidence = map[string]any{"multica_comment": key, "cost": "$5"}
	return env
}

// livingFixture judges with *outcome, so a test can change the judge's mind,
// and counts judgments.
func livingFixture(t *testing.T) (f fixture, outcome *types.Outcome, judged *int) {
	t.Helper()
	outcome, judged = new(types.Outcome), new(int)
	*outcome = types.OutcomeEscalate
	f = setup(t, t.TempDir(), cfg(), func(ctx context.Context, req engine.EvaluationRequest) (types.Judged, error) {
		*judged++
		return judgment(*outcome)(ctx, req)
	})
	return f, outcome, judged
}

func resubmit(t *testing.T, f fixture, env types.Envelope) store.IntakeResult {
	t.Helper()
	result, err := f.engine.Intake(t.Context(), env)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestRepeatedAskCoalescesOntoTheOpenHumanAsk(t *testing.T) {
	f, outcome, judged := livingFixture(t)
	first := intake(t, f, subjectPacket("first"))
	tick(t, f)

	// The judge would now auto-answer or bounce; a repeat must not reach it.
	*outcome = types.OutcomeAutoAnswer
	for i := range 5 {
		env := subjectPacket("repeat-" + strconv.Itoa(i))
		env.Question = "Proceed with  the example?\n"
		deadline := f.clock.Now().Add(10 * 24 * time.Hour)
		env.Deadline = &deadline
		if got := resubmit(t, f, env); got.Created || got.Escalation.ID != first.ID || len(got.Withdraw) != 0 {
			t.Fatalf("repeat %d: %+v", i, got)
		}
		tick(t, f)
	}
	item := escalation(t, f, first.ID)
	if item.State != types.StateDelivered || item.Closed != nil || item.Judged.Outcome != types.OutcomeEscalate {
		t.Fatalf("open human ask changed: %+v", item)
	}
	if *judged != 1 || len(f.router.delivered) != 1 || len(f.router.withdrawn) != 0 {
		t.Fatalf("judged %d, delivered %d, withdrawn %v", *judged, len(f.router.delivered), f.router.withdrawn)
	}
	if expires, err := f.db.ExpiresAt(t.Context(), first.ID); err != nil || !expires.Equal(testTime.Add(11*24*time.Hour)) {
		t.Fatalf("expiry %v, %v", expires, err)
	}
}

func TestCoalescedKeyKeepsItsReceiptAfterTheAnswer(t *testing.T) {
	f, _, judged := livingFixture(t)
	first := intake(t, f, subjectPacket("first"))
	tick(t, f)
	repeat := subjectPacket("repeat")
	resubmit(t, f, repeat)
	token := f.router.delivered[0].request.AnswerToken
	if _, err := f.engine.Resolve(t.Context(), first.ID, store.Resolution{Token: token, Choice: "yes", By: "human"}); err != nil {
		t.Fatal(err)
	}
	if got := resubmit(t, f, repeat); got.Created || got.Escalation.Closed == nil || got.Escalation.Closed.Choice != "yes" {
		t.Fatalf("retry lost the answer: %+v", got)
	}
	repeat.Question = "Something else?"
	if _, err := f.engine.Intake(t.Context(), repeat); !errors.Is(err, store.ErrIdempotencyConflict) {
		t.Fatalf("changed body under a coalesced key: %v", err)
	}
	// Once the ask is settled, a new submission is a new request.
	intake(t, f, subjectPacket("after-answer"))
	tick(t, f)
	if *judged != 2 {
		t.Fatalf("judged %d", *judged)
	}
}

func TestChangedFactsReplaceTheAskAndStayWithTheHuman(t *testing.T) {
	for _, outcome := range []types.Outcome{types.OutcomeAutoAnswer, types.OutcomeBounce} {
		for _, explicit := range []bool{false, true} {
			t.Run(string(outcome)+"/supersedes="+strconv.FormatBool(explicit), func(t *testing.T) {
				f, judge, judged := livingFixture(t)
				prior := intake(t, f, subjectPacket("first"))
				tick(t, f)
				*judge = outcome
				// Neither a mode switch nor a chain of unjudged revisions may
				// take the decision away from the human.
				if err := f.db.SetKV(t.Context(), "mode:default", config.ModeShadow); err != nil {
					t.Fatal(err)
				}
				for i := range 3 {
					env := subjectPacket("revision-" + strconv.Itoa(i))
					env.Evidence["cost"] = "$" + strconv.Itoa(100+i)
					if explicit {
						env.Question, env.Supersedes = "Reworded "+strconv.Itoa(i)+"?", prior.ID
					}
					next := intake(t, f, env)
					if got := assertClosed(t, f, prior.ID, types.ClosedWithdrawn); got.Reason != "superseded by "+next.ID {
						t.Fatalf("audit trail: %+v", got)
					}
					prior = next
				}
				tick(t, f)
				item := escalation(t, f, prior.ID)
				if item.State != types.StateDelivered || item.Mode != config.ModeLive ||
					item.Judged.Outcome != types.OutcomeEscalate || item.Judged.Guard != "open_human_ask" {
					t.Fatalf("human decision was downgraded: %+v %+v", item, item.Judged)
				}
				if *judged != 2 || len(f.router.delivered) != 2 || len(f.router.withdrawn) != 1 {
					t.Fatalf("judged %d, delivered %d, withdrawn %v", *judged, len(f.router.delivered), f.router.withdrawn)
				}
				// The answer to the old text cannot settle the new one.
				_, err := f.engine.Resolve(t.Context(), prior.ID, store.Resolution{Token: f.router.delivered[0].request.AnswerToken, Choice: "yes"})
				if !errors.Is(err, store.ErrInvalidToken) {
					t.Fatalf("stale answer: %v", err)
				}
			})
		}
	}
}

func TestRepeatOfADismissedAskReachesTheHumanAgain(t *testing.T) {
	f, outcome, _ := livingFixture(t)
	first := intake(t, f, subjectPacket("first"))
	tick(t, f)
	active, err := f.db.ActiveDeliveries(t.Context())
	if err != nil || len(active) != 1 {
		t.Fatalf("active: %+v, %v", active, err)
	}
	if _, err := f.db.ApplyPoll(t.Context(), active[0], types.PollResult{State: types.PollDismissed}); err != nil {
		t.Fatal(err)
	}
	*outcome = types.OutcomeAutoAnswer
	next := intake(t, f, subjectPacket("again"))
	tick(t, f)
	assertClosed(t, f, first.ID, types.ClosedWithdrawn)
	if item := escalation(t, f, next.ID); item.State != types.StateDelivered || len(f.router.delivered) != 2 {
		t.Fatalf("dismissed ask did not resurface: %+v", item)
	}
}

func TestSupersedesResolvesACoalescedKey(t *testing.T) {
	f, _, _ := livingFixture(t)
	first := intake(t, f, subjectPacket("first"))
	tick(t, f)
	resubmit(t, f, subjectPacket("repeat"))
	env := subjectPacket("revision")
	env.Question, env.Supersedes = "Reworded?", "repeat"
	intake(t, f, env)
	assertClosed(t, f, first.ID, types.ClosedWithdrawn)
}

// A subject can carry several decisions and askers. Merging them would lose a
// human decision or an asker's callback.
func TestDistinctAsksOnOneSubjectStaySeparate(t *testing.T) {
	for name, change := range map[string]func(*types.Envelope){
		"question":   func(e *types.Envelope) { e.Question = "Roll out the release?" },
		"asker":      func(e *types.Envelope) { e.Asker.ID = "agent-2" },
		"no asker":   func(e *types.Envelope) { e.Asker = nil },
		"subject":    func(e *types.Envelope) { e.Subject.Key = "TASK-2" },
		"no subject": func(e *types.Envelope) { e.Subject = nil },
	} {
		t.Run(name, func(t *testing.T) {
			f, outcome, _ := livingFixture(t)
			first := intake(t, f, subjectPacket("first"))
			tick(t, f)
			*outcome = types.OutcomeAutoAnswer
			env := subjectPacket("second")
			change(&env)
			second := intake(t, f, env)
			tick(t, f)
			// The second ask is judged on its own; the open one is untouched.
			assertClosed(t, f, second.ID, types.ClosedAutoAnswered)
			if item := escalation(t, f, first.ID); item.State != types.StateDelivered || len(f.router.withdrawn) != 0 {
				t.Fatalf("open human ask changed: %+v", item)
			}
		})
	}
}

func TestRevisingAnAskNoHumanHoldsIsJudgedNormally(t *testing.T) {
	f, outcome, _ := livingFixture(t)
	*outcome = types.OutcomeAutoAnswer
	intake(t, f, subjectPacket("first"))
	env := subjectPacket("revision")
	env.Evidence["cost"] = "$6"
	next := intake(t, f, env)
	tick(t, f)
	assertClosed(t, f, next.ID, types.ClosedAutoAnswered)
}
