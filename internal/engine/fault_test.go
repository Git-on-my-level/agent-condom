package engine_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/engine"
	"github.com/Git-on-my-level/agent-condom/internal/judge"
	"github.com/Git-on-my-level/agent-condom/internal/policy"
	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func TestOutageStormAcrossRestart(t *testing.T) {
	for _, fault := range []struct{ name, cmd string }{{"crash", "kill -KILL $$"}, {"timeout", "exec sleep 30"}} {
		t.Run(fault.name, func(t *testing.T) {
			dir := t.TempDir()
			c := cfg()
			c.Judge.Final = types.OutcomeHold
			c.Judge.Chain = []config.JudgeRunner{{Argv: []string{"sh", "-c", fault.cmd}, Attempts: 1, Timeout: "40ms"}}
			runner := judge.NewChainRunner(c.Judge, config.ProjectConfig{})
			broken := func(ctx context.Context, req engine.EvaluationRequest) (types.Judged, error) {
				j, _ := runner.Run(ctx, req.Escalation.Envelope, policy.Policy{}, testTime, nil, false)
				return j, nil
			}
			f := setup(t, dir, c, broken)
			var ids []string
			for i := range 20 {
				env := packet(fmt.Sprintf("outage-%d", i))
				if i%2 == 0 {
					env.ClassesClaimed = []string{"access"}
				}
				ids = append(ids, intake(t, f, env).ID)
			}
			tick(t, f)
			if len(f.router.alerts) != 1 || len(f.router.delivered) != 0 {
				t.Fatal("expected a single alert and no deliveries")
			}
			if err := f.db.Close(); err != nil {
				t.Fatal(err)
			}
			f = setup(t, dir, c, broken)
			f.clock.Advance(time.Minute)
			urgent := packet("priority")
			urgent.P0 = true
			id := intake(t, f, urgent).ID
			tick(t, f)
			if len(f.router.alerts) != 0 || len(f.router.delivered) != 1 || f.router.delivered[0].request.EscalationID != id {
				t.Fatal("restart repeated the alert or misrouted priority request")
			}
			for _, id := range ids {
				item := escalation(t, f, id)
				if item.Closed != nil || item.Judged == nil || item.Judged.Outcome != types.OutcomeHold || item.Judged.JudgeError == "" {
					t.Fatalf("lost held request %s", id)
				}
			}
			if err := f.db.Close(); err != nil {
				t.Fatal(err)
			}
			f = setup(t, dir, c, judgment(types.OutcomeEscalate))
			f.clock.Advance(2 * time.Minute)
			tick(t, f)
			tick(t, f)
			seen := map[string]int{}
			for _, call := range f.router.delivered {
				seen[call.request.EscalationID]++
			}
			if len(f.router.delivered) != len(ids) || len(f.router.alerts) != 0 {
				t.Fatal("unexpected delivery or alert on recovery")
			}
			for _, id := range ids {
				if seen[id] != 1 {
					t.Fatalf("deliveries for %s: %d", id, seen[id])
				}
			}
		})
	}
}

func TestLockedIntakeAndConcurrentRetries(t *testing.T) {
	dir := t.TempDir()
	f := setup(t, dir, cfg(), judgment(types.OutcomeEscalate))
	writer, err := sql.Open("sqlite", filepath.Join(dir, "acdm.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	tx, err := writer.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec("UPDATE escalations SET state=state WHERE 0"); err != nil {
		t.Fatal(err)
	}
	env := packet("contested")
	// SQLite may return extended BUSY codes, whose low byte is SQLITE_BUSY.
	var sqliteErr interface{ Code() int }
	if res, err := f.engine.Intake(t.Context(), env); !errors.As(err, &sqliteErr) || sqliteErr.Code()&255 != 5 || res.Created {
		t.Fatalf("expected SQLITE_BUSY with no receipt: %+v %v", res, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	const n = 32
	type reply struct {
		result store.IntakeResult
		err    error
	}
	replies := make(chan reply, n)
	for range n {
		go func() { r, err := f.engine.Intake(t.Context(), env); replies <- reply{r, err} }()
	}
	var id string
	created := 0
	for range n {
		r := <-replies
		if r.err != nil {
			t.Fatal(r.err)
		}
		if id == "" {
			id = r.result.Escalation.ID
		}
		if id == "" || r.result.Escalation.ID != id {
			t.Fatal("retry returned a different receipt")
		}
		if r.result.Created {
			created++
		}
	}
	tick(t, f)
	if created != 1 || len(f.router.delivered) != 1 || f.router.delivered[0].request.EscalationID != id {
		t.Fatal("contention duplicated or lost intake")
	}
}

func TestBurstSubscriptionAndReturnAfterRestart(t *testing.T) {
	c := cfg()
	p := c.Projects["default"]
	p.SubscribeDuplicates = true
	p.ReturnOption = "Return to sender"
	c.Projects["default"] = p
	dir := t.TempDir()
	root := ""
	choose := func(context.Context, engine.EvaluationRequest) (types.Judged, error) {
		return types.Judged{Outcome: types.OutcomeEscalate, DuplicateOf: root}, nil
	}
	f := setup(t, dir, c, choose)
	id := intake(t, f, packet("root")).ID
	tick(t, f)
	root = id
	var subs []string
	for i := range 24 {
		subs = append(subs, intake(t, f, packet(fmt.Sprintf("subscriber-%d", i))).ID)
	}
	tick(t, f)
	if len(f.router.delivered) != 1 {
		t.Fatal("burst did not coalesce")
	}
	req := f.router.delivered[0].request
	if req.Judged.ReturnOption != p.ReturnOption {
		t.Fatal("option not presented")
	}
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	p.ReturnOption = "New option"
	c.Projects["default"] = p
	f = setup(t, dir, c, choose)
	_, err := f.engine.Resolve(t.Context(), id, store.Resolution{Token: req.AnswerToken, Text: req.Judged.ReturnOption, By: "reviewer", Remember: types.RememberAuto})
	if err != nil {
		t.Fatal(err)
	}
	tick(t, f)
	tick(t, f)
	closed := escalation(t, f, id).Closed
	if closed == nil || closed.State != types.ClosedBounced || closed.Reason != req.Judged.ReturnOption || closed.Text != closed.Reason || closed.Choice != "" {
		t.Fatalf("invalid return: %+v", closed)
	}
	if len(f.router.delivered) != len(subs) {
		t.Fatal("unanswered subscriptions did not reroute")
	}
	for _, id := range subs {
		item := escalation(t, f, id)
		if item.Closed != nil || item.State != types.StateDelivered || item.Judged.DuplicateOf != "" {
			t.Fatalf("return incorrectly settled %s", id)
		}
	}
}
