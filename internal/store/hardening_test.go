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
		Project:           "default",
		Classes:           []string{"spend"},
		RuleText:          "Approve routine CI runner renewals under $20/mo",
		Question:          "Can CI runner renewals under $20/mo be auto-approved?",
		Words:             "Yes, routine CI runner renewals under $20/mo are fine.",
		Status:            "conditional",
		Condition:         "under $20/mo",
		SurvivingExcerpts: []string{"No unpriced clusters"},
		CreatedBy:         "Alex",
		ExpiresAt:         &exp,
	}); err != nil {
		t.Fatal(err)
	}
	active, err := db.ActivePrecedents(t.Context(), "default")
	if err != nil || len(active) != 1 || active[0].ID == "" || !active[0].Active ||
		active[0].Question != "Can CI runner renewals under $20/mo be auto-approved?" ||
		active[0].Words != "Yes, routine CI runner renewals under $20/mo are fine." ||
		active[0].Status != "conditional" || active[0].Condition != "under $20/mo" ||
		len(active[0].SurvivingExcerpts) != 1 || active[0].SurvivingExcerpts[0] != "No unpriced clusters" {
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

func TestResolvePrecedentWriteGuardsAndProvenance(t *testing.T) {
	clock := types.NewFakeClock(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))
	db, err := store.Open(t.Context(), store.Options{Node: "node", DataDir: t.TempDir(), Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	makeDelivered := func(key, question string) (string, string) {
		t.Helper()
		res, err := db.CreateOrGetEscalationTTL(t.Context(), types.Envelope{
			IdempotencyKey: key, Project: "default", Question: question, Recommendation: "Proceed", Default: "Hold",
		}, "live", time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.SaveJudgment(t.Context(), res.Escalation.ID, types.Judged{
			ReturnOption: "Return to sender", Outcome: types.OutcomeEscalate, Urgency: types.UrgencyAsync, Classes: []string{"access"}, Source: types.SourceJudge,
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.StartRouting(t.Context(), res.Escalation.ID); err != nil {
			t.Fatal(err)
		}
		token, err := db.BeginDelivery(t.Context(), types.Delivery{
			DeliveryID: key + ":d0", EscalationID: res.Escalation.ID, Channel: "inbox", ChainIndex: 0,
		})
		if err != nil {
			t.Fatal(err)
		}
		return res.Escalation.ID, token
	}

	id, tok := makeDelivered("return", "Proceed?")
	tr, err := db.ResolveEscalation(t.Context(), id, store.Resolution{Token: tok, Text: "Return to sender", By: "reviewer", Remember: "always proceed"})
	if err != nil || tr.Precedent != nil || tr.Escalation.Closed.State != types.ClosedBounced || tr.Escalation.Closed.Reason != "Return to sender" {
		t.Fatalf("return: %+v %v", tr, err)
	}
	pollID, _ := makeDelivered("poll-return", "Proceed?")
	d := types.Delivery{DeliveryID: "poll-return:d0", EscalationID: pollID, Channel: "inbox", Handle: "ticket", Status: types.DeliveryDelivered}
	if err := db.RecordDelivery(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	pollResult, err := db.ApplyPoll(t.Context(), d, types.PollResult{State: types.PollAnswered, Choice: "Return to sender", By: "reviewer"})
	if err != nil || pollResult.Escalation.Closed.State != types.ClosedBounced || pollResult.Escalation.Closed.Text != "Return to sender" || pollResult.Escalation.Closed.Choice != "" {
		t.Fatalf("poll: %+v %v", pollResult, err)
	}
	// @auto skips one-time tactical approvals without blocking human resolution.
	id1, tok1 := makeDelivered("one-time-auto", "Merge PR #42 now?")
	tr1, err := db.ResolveEscalation(t.Context(), id1, store.Resolution{
		Token: tok1, Choice: "Approved", By: "David", Remember: types.RememberAuto,
	})
	if err != nil || tr1.Escalation.Closed == nil || tr1.Precedent != nil {
		t.Fatalf("@auto one-time resolve: tr=%+v err=%v", tr1, err)
	}

	// Explicit --remember refuses one-time approvals unless AllowOneTime is set.
	id2, tok2 := makeDelivered("one-time-explicit", "Merge PR #43 now?")
	if _, err := db.ResolveEscalation(t.Context(), id2, store.Resolution{
		Token: tok2, Choice: "Yes, merge this PR", By: "David", Remember: "Yes, merge this PR",
	}); err == nil {
		t.Fatal("expected explicit one-time --remember to be refused")
	}
	tr2, err := db.ResolveEscalation(t.Context(), id2, store.Resolution{
		Token: tok2, Choice: "Proceed", Text: "Admin-merge green PRs automatically", By: "David",
		Remember: "Admin-merge green PRs automatically",
	})
	if err != nil || tr2.Precedent == nil || tr2.Precedent.SourceEscalationID != id2 ||
		tr2.Precedent.Question != "Merge PR #43 now?" || len(tr2.Precedent.Options) != 2 || !tr2.Precedent.Options[0].Picked {
		t.Fatalf("explicit standing --remember: tr=%+v err=%v", tr2, err)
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

func TestRecordDeliveryExtend(t *testing.T) {
	ctx := t.Context()
	clock := types.NewFakeClock(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))
	db, err := store.Open(ctx, store.Options{Node: "node", DataDir: t.TempDir(), Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Intake grants 24 hours past the deadline, subject to the minimum TTL.
	deadline := clock.Now().Add(-24*time.Hour + 10*time.Minute)
	for _, key := range []string{"extended", "ordinary"} {
		res, err := db.CreateOrGetEscalationTTL(ctx, types.Envelope{IdempotencyKey: key, Project: "default", Question: "Proceed?", Deadline: &deadline}, "live", 10*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		d := types.Delivery{DeliveryID: key + ":d", EscalationID: res.Escalation.ID, Channel: "operator"}
		if _, err := db.BeginDelivery(ctx, d); err != nil {
			t.Fatal(err)
		}
		d.Status, d.Handle, d.Attempts = types.DeliveryDelivered, key, 1
		want := clock.Now().Add(10 * time.Minute)
		if key == "extended" {
			want = clock.Now().Add(24 * time.Hour)
			err = db.RecordDeliveryExtend(ctx, d, want)
		} else {
			err = db.RecordDelivery(ctx, d)
		}
		if err != nil {
			t.Fatal(err)
		}
		item, err := db.GetEscalation(ctx, d.EscalationID)
		if err != nil || item.State != types.StateDelivered {
			t.Fatal(item, err)
		}
		expires, err := db.ExpiresAt(ctx, d.EscalationID)
		if err != nil || !expires.Equal(want) {
			t.Fatal(expires, want, err)
		}
		got, err := db.GetDelivery(ctx, d.DeliveryID)
		if err != nil || got.Status != types.DeliveryDelivered {
			t.Fatal(got, err)
		}
	}
}
