package engine_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/engine"
	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func TestUndeliverableRequeuesWithBackoffBeforeClosing(t *testing.T) {
	options := cfg()
	options.Alerts.OutOfBand = []string{"oob"}
	options.Alerts.UndeliverableRequeue = []string{"30m", "2h"}
	f := setup(t, t.TempDir(), options, judgment(types.OutcomeEscalate))
	f.router.deliverErr["operator"] = types.ErrPermanent
	item := intake(t, f, packet("requeue"))

	tick(t, f)
	if got := escalation(t, f, item.ID); got.Closed != nil || len(f.router.delivered) != 1 {
		t.Fatalf("first exhaustion closed the escalation: %+v, deliveries %d", got, len(f.router.delivered))
	}
	if len(f.router.alerts) != 1 || f.router.alerts[0].Condition != "undeliverable_requeued" || f.router.alertChans[0] != "oob" {
		t.Fatalf("round 1 alert = %+v on %v", f.router.alerts, f.router.alertChans)
	}
	tick(t, f)
	if len(f.router.delivered) != 1 {
		t.Fatalf("retried before the backoff elapsed: %d deliveries", len(f.router.delivered))
	}

	f.clock.Advance(31 * time.Minute)
	tick(t, f)
	if len(f.router.delivered) != 2 || len(f.router.alerts) != 2 || escalation(t, f, item.ID).Closed != nil {
		t.Fatalf("round 2: deliveries %d, alerts %+v", len(f.router.delivered), f.router.alerts)
	}

	f.clock.Advance(2*time.Hour + time.Minute)
	tick(t, f)
	assertClosed(t, f, item.ID, types.ClosedUndeliverable)
	last := f.router.alerts[len(f.router.alerts)-1]
	if len(f.router.delivered) != 3 || last.Condition != "undeliverable" || f.router.alertChans[len(f.router.alertChans)-1] != "oob" {
		t.Fatalf("final: deliveries %d, alerts %+v on %v", len(f.router.delivered), f.router.alerts, f.router.alertChans)
	}
}

func TestUndeliverableRequeueRecoversWhenChannelReturns(t *testing.T) {
	options := cfg()
	options.Alerts.UndeliverableRequeue = []string{"10m"}
	f := setup(t, t.TempDir(), options, judgment(types.OutcomeEscalate))
	f.router.deliverErr["operator"] = types.ErrPermanent
	item := intake(t, f, packet("requeue-recovers"))
	tick(t, f)
	delete(f.router.deliverErr, "operator")
	f.clock.Advance(11 * time.Minute)
	tick(t, f)
	if got := escalation(t, f, item.ID); got.State != types.StateDelivered || got.Closed != nil {
		t.Fatalf("expected delivered after requeue, got %+v", got)
	}
	if f.router.alertChans[0] != "alert" {
		t.Fatalf("out_of_band should default to alerts.chain, got %v", f.router.alertChans)
	}
}

func agingConfig() *config.Config {
	options := cfg()
	options.Projects["default"].Routes[0].Chain = []string{"t3", "inbox"}
	options.Channels = map[string]config.ChannelConfig{
		"t3":    {StaleAfter: "24h", StaleChain: []string{"inbox"}},
		"inbox": {},
	}
	return options
}

func TestStaleEscalationMovesToBatchAndFreesSlot(t *testing.T) {
	f := setup(t, t.TempDir(), agingConfig(), judgment(types.OutcomeEscalate))
	item := intake(t, f, packet("stale"))
	tick(t, f)
	if len(f.router.delivered) != 1 || f.router.delivered[0].channel != "t3" {
		t.Fatalf("initial delivery = %+v", f.router.delivered)
	}
	f.clock.Advance(23 * time.Hour)
	tick(t, f)
	if len(f.router.delivered) != 1 || len(f.router.withdrawn) != 0 {
		t.Fatalf("aged early: %+v, withdrawn %v", f.router.delivered, f.router.withdrawn)
	}
	f.clock.Advance(2 * time.Hour)
	tick(t, f)
	if len(f.router.delivered) != 2 || f.router.delivered[1].channel != "inbox" {
		t.Fatalf("aged delivery = %+v", f.router.delivered)
	}
	if len(f.router.withdrawn) != 1 || f.router.withdrawn[0] != "handle-"+item.ID+":delivery:0" {
		t.Fatalf("withdrawn = %v", f.router.withdrawn)
	}
	got := escalation(t, f, item.ID)
	if got.Closed != nil || got.State != types.StateDelivered {
		t.Fatalf("escalation must stay open on the batch surface: %+v", got)
	}
	tick(t, f)
	if len(f.router.delivered) != 2 || len(f.router.withdrawn) != 1 {
		t.Fatalf("aging repeated: %+v, %v", f.router.delivered, f.router.withdrawn)
	}
}

func TestStaleEscalationKeepsSlotWhenBatchFails(t *testing.T) {
	f := setup(t, t.TempDir(), agingConfig(), judgment(types.OutcomeEscalate))
	item := intake(t, f, packet("stale-fails"))
	tick(t, f)
	f.router.deliverErr["inbox"] = types.ErrPermanent
	f.clock.Advance(25 * time.Hour)
	tick(t, f)
	if len(f.router.withdrawn) != 0 || escalation(t, f, item.ID).State != types.StateDelivered {
		t.Fatalf("withdrew without a replacement: %v", f.router.withdrawn)
	}
}

func TestStaleAgingSkipsP0(t *testing.T) {
	f := setup(t, t.TempDir(), agingConfig(), judgment(types.OutcomeEscalate))
	env := packet("stale-p0")
	env.P0 = true
	intake(t, f, env)
	tick(t, f)
	f.clock.Advance(48 * time.Hour)
	tick(t, f)
	if len(f.router.delivered) != 1 || len(f.router.withdrawn) != 0 {
		t.Fatalf("P0 was aged: %+v, %v", f.router.delivered, f.router.withdrawn)
	}
}

func TestResolveAutoRememberRecordsPrecedent(t *testing.T) {
	f := setup(t, t.TempDir(), cfg(), judgment(types.OutcomeEscalate))
	item := intake(t, f, packet("auto-remember"))
	tick(t, f)
	token := f.router.delivered[0].request.AnswerToken
	if _, err := f.engine.Resolve(t.Context(), item.ID, store.Resolution{
		Token: token, Text: "approve the smaller change", By: "David", Remember: types.RememberAuto,
	}); err != nil {
		t.Fatal(err)
	}
	rules, err := f.db.ActivePrecedents(t.Context(), "default")
	if err != nil || len(rules) != 1 {
		t.Fatalf("precedents = %+v, %v", rules, err)
	}
	rule := rules[0]
	if !strings.Contains(rule.RuleText, "Context, not a standing rule") || !strings.Contains(rule.RuleText, "Proceed with the example?") || !strings.Contains(rule.RuleText, "approve the smaller change") ||
		!strings.Contains(rule.RuleText, "David") || rule.ExpiresAt == nil ||
		rule.ExpiresAt.Sub(testTime) != time.Duration(types.AutoRememberDays)*24*time.Hour {
		t.Fatalf("auto precedent = %+v", rule)
	}
}

func TestAutoRememberSkipsClasslessEscalations(t *testing.T) {
	classless := func(context.Context, engine.EvaluationRequest) (types.Judged, error) {
		return types.Judged{Outcome: types.OutcomeEscalate, Decision: "x"}, nil
	}
	f := setup(t, t.TempDir(), cfg(), classless)
	item := intake(t, f, packet("auto-remember-classless"))
	tick(t, f)
	if _, err := f.engine.Resolve(t.Context(), item.ID, store.Resolution{
		Token: f.router.delivered[0].request.AnswerToken, Text: "confidential answer", By: "David",
		Remember: types.RememberAuto,
	}); err != nil {
		t.Fatal(err)
	}
	assertClosed(t, f, item.ID, types.ClosedResolved)
	if rules, err := f.db.ActivePrecedents(t.Context(), "default"); err != nil || len(rules) != 0 {
		t.Fatalf("classless auto precedent leaked: %+v, %v", rules, err)
	}
}

func TestDeferredStaleHandoffDoesNotResendPrimary(t *testing.T) {
	f := setup(t, t.TempDir(), agingConfig(), judgment(types.OutcomeEscalate))
	f.router.deferChannel = map[string]bool{"inbox": true}
	item := intake(t, f, packet("stale-deferred"))
	tick(t, f)
	f.clock.Advance(25 * time.Hour)
	tick(t, f) // stale handoff defers; parent may become deferred
	tick(t, f) // routing must not resend the delivered primary
	primary := 0
	for _, call := range f.router.delivered {
		if call.channel == "t3" {
			primary++
		}
	}
	if primary != 1 || len(f.router.withdrawn) != 0 {
		t.Fatalf("primary resent %d times, withdrawn %v", primary, f.router.withdrawn)
	}
	delete(f.router.deferChannel, "inbox")
	tick(t, f)
	if len(f.router.withdrawn) != 1 || escalation(t, f, item.ID).Closed != nil {
		t.Fatalf("handoff after deferral: withdrawn %v", f.router.withdrawn)
	}
}

// A deaf peer on the last channel must not skip the requeue wait.
type deafRouter struct{ *fakeRouter }

func (deafRouter) Deaf(string) bool { return true }

func TestDeafLastChannelWaitsOutRequeue(t *testing.T) {
	testDeafRequeue(t, []string{"operator"})
}

func TestDeafRequeueBeforeRejectedChannel(t *testing.T) {
	testDeafRequeue(t, []string{"operator", "other"})
}

func testDeafRequeue(t *testing.T, chain []string) {
	options := cfg()
	options.Projects["default"].Routes[0].Chain = chain
	options.Channels = map[string]config.ChannelConfig{"operator": {}, "other": {}}
	options.Alerts.UndeliverableRequeue = []string{"30m", "2h"}
	clock := types.NewFakeClock(testTime)
	dir := t.TempDir()
	db, err := store.Open(t.Context(), store.Options{DataDir: dir, CorpusDir: dir + "/corpus", Node: "node", Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	fr := &fakeRouter{deliverErr: map[string]error{"operator": types.ErrPermanent, "other": types.ErrRejected}}
	eng, err := engine.New(db, judgment(types.OutcomeEscalate), deafRouter{fr}, engine.Options{Config: options, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	result, err := eng.Intake(t.Context(), packet("deaf-requeue"))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if err := eng.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	item, _ := db.GetEscalation(t.Context(), result.Escalation.ID)
	if item.Closed != nil || len(fr.delivered) != len(chain) {
		t.Fatalf("deaf channel spent requeue rounds without waiting: %+v, deliveries %d", item.Closed, len(fr.delivered))
	}
}

func TestInputRejectionSurvivesChainRequeue(t *testing.T) {
	options := cfg()
	options.Alerts.UndeliverableRequeue = []string{"10m"}
	options.Projects["default"].Routes[0].Chain = []string{"operator", "other"}
	options.Channels = map[string]config.ChannelConfig{"operator": {}, "other": {}}
	f := setup(t, t.TempDir(), options, judgment(types.OutcomeEscalate))
	f.router.deliverErr["operator"] = types.ErrRejected
	f.router.deliverErr["other"] = types.ErrPermanent
	item := intake(t, f, packet("invalid-input"))
	tick(t, f)
	if len(f.router.delivered) != 2 {
		t.Fatalf("expected fallback on same tick: %+v", f.router.delivered)
	}
	delete(f.router.deliverErr, "other")
	f.clock.Advance(11 * time.Minute)
	tick(t, f)
	if len(f.router.delivered) != 3 || escalation(t, f, item.ID).State != types.StateDelivered {
		t.Fatalf("rejected packet retried or fallback lost: %+v", f.router.delivered)
	}
}

func TestInputRejectionAloneClosesWithReason(t *testing.T) {
	options := cfg()
	options.Alerts.UndeliverableRequeue = []string{"10m"}
	f := setup(t, t.TempDir(), options, judgment(types.OutcomeEscalate))
	f.router.deliverErr["operator"] = types.ErrRejected
	item := intake(t, f, packet("invalid-only"))
	tick(t, f)
	assertClosed(t, f, item.ID, types.ClosedUndeliverable)
	if !strings.Contains(escalation(t, f, item.ID).Closed.Reason, "invalid request") {
		t.Fatal("missing rejection reason")
	}
}
