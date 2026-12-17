package router

import (
	"context"
	"crypto/sha256"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

type memoryStore struct {
	saved map[string]Work
}

func (s *memoryStore) Save(_ context.Context, work Work) error {
	s.saved[work.Delivery.DeliveryID] = work
	return nil
}

func (s *memoryStore) Ready(_ context.Context, now time.Time) ([]Work, error) {
	var out []Work
	for _, item := range s.saved {
		d := item.Delivery
		if d.Status == types.DeliveryDeferred || ((d.Status == types.DeliveryPending || d.Status == types.DeliveryUncertain) &&
			(d.NextRetryAt == nil || !now.Before(*d.NextRetryAt))) {
			out = append(out, item)
		}
	}
	return out, nil
}

func (s *memoryStore) ActiveHandle(_ context.Context, channel, key string) (string, error) {
	for _, item := range s.saved {
		if item.Delivery.Status == types.DeliveryDelivered && item.Delivery.Channel == channel &&
			subjectKey(item.Escalation.Envelope) == key {
			return item.Delivery.Handle, nil
		}
	}
	return "", nil
}

func (s *memoryStore) SentSince(_ context.Context, channel string, cutoff time.Time, exclude string) (int, error) {
	n := 0
	for id, item := range s.saved {
		if d := item.Delivery; id != exclude && d.Channel == channel && d.UpdatedAt.After(cutoff) &&
			(d.Status == types.DeliveryDelivered || d.Status == types.DeliveryWithdrawn) {
			n++
		}
	}
	return n, nil
}

type fakeDriver struct {
	open      map[string]bool
	deliver   func(types.DeliverRequest) (types.DeliverResponse, error)
	find      func(types.FindRequest) (types.FindResponse, error)
	poll      func(types.PollRequest) types.PollResponse
	withdrawn []types.WithdrawRequest
	requests  []types.DeliverRequest
	finds     int
}

func (d *fakeDriver) Deliver(_ context.Context, req types.DeliverRequest) (types.DeliverResponse, error) {
	d.requests = append(d.requests, req)
	if d.deliver != nil {
		return d.deliver(req)
	}
	handle := req.ExistingHandle
	if handle == "" {
		handle = "handle-" + req.DeliveryID
	}
	d.open[handle] = true
	return types.DeliverResponse{Status: types.DeliveryDelivered, Handle: handle}, nil
}

func (d *fakeDriver) Find(_ context.Context, req types.FindRequest) (types.FindResponse, error) {
	d.finds++
	if d.find != nil {
		return d.find(req)
	}
	return types.FindResponse{}, nil
}

func (d *fakeDriver) Withdraw(_ context.Context, req types.WithdrawRequest) error {
	d.withdrawn = append(d.withdrawn, req)
	delete(d.open, req.Handle)
	return nil
}

func (d *fakeDriver) OpenCount(context.Context, types.OpenCountRequest) (types.OpenCountResponse, error) {
	return types.OpenCountResponse{Open: len(d.open)}, nil
}

func (d *fakeDriver) Poll(_ context.Context, req types.PollRequest) (types.PollResponse, error) {
	if d.poll != nil {
		return d.poll(req), nil
	}
	out := types.PollResponse{Results: make(map[string]types.PollResult)}
	for _, handle := range req.Handles {
		state := types.PollDismissed
		if d.open[handle] {
			state = types.PollOpen
		}
		out.Results[handle] = types.PollResult{State: state}
	}
	return out, nil
}

type deafHome string

func (h deafHome) Deaf(home string) bool { return string(h) == home }

func makeRouter(channels map[string]config.ChannelConfig, drivers map[string]types.Driver, peer PeerHealth, alert AlertFunc) (*Router, *memoryStore, *types.FakeClock) {
	store := &memoryStore{saved: make(map[string]Work)}
	clock := types.NewFakeClock(time.Unix(3600, 0))
	cfg := &config.Config{Channels: channels, Projects: map[string]config.ProjectConfig{
		"sample": {Routes: []config.Route{{Chain: []string{"first"}}}},
	}}
	return New("local", cfg, drivers, store, peer, clock, alert), store, clock
}

func newWork(id string, clock types.Clock) Work {
	return Work{Escalation: types.Escalation{ID: id, CreatedAt: clock.Now(), Envelope: types.Envelope{
		Project: "sample", Question: "Choose an action", Subject: &types.Subject{Key: id},
	}}}
}

func routeOK(t *testing.T, r *Router, work Work, want types.DeliveryStatus) Result {
	t.Helper()
	got, err := r.Route(context.Background(), work)
	if err != nil || got.Work.Delivery.Status != want {
		t.Fatalf("Route %s = %s, %v, want %s", work.Escalation.ID, got.Work.Delivery.Status, err, want)
	}
	return got
}

func tickOK(t *testing.T, r *Router) []Result {
	t.Helper()
	res, err := r.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestMatchRouteUsesDeclarationOrderAndEffectiveKind(t *testing.T) {
	p0, no := true, false
	rules := []config.Route{
		{Kind: "review", Chain: []string{"review"}},
		{Kind: "decision", Urgency: types.UrgencyBlocking, P0: &p0, Judge: &no, Chain: []string{"urgent", "local"}},
		{Chain: []string{"fallback"}},
	}
	env := types.Envelope{P0: true}
	chain, skip := MatchRoute(rules, env, types.UrgencyBlocking)
	if !skip || !reflect.DeepEqual(chain, []string{"urgent", "local"}) {
		t.Fatalf("MatchRoute = %v, %t", chain, skip)
	}
	env.P0 = false
	chain, skip = MatchRoute(rules, env, types.UrgencyBlocking)
	if skip || !reflect.DeepEqual(chain, []string{"fallback"}) {
		t.Fatalf("MatchRoute fallback = %v, %t", chain, skip)
	}
}

func TestBreakerRepeatsAndDrainsInPriorityOrder(t *testing.T) {
	d := &fakeDriver{open: make(map[string]bool)}
	var alerts []Breaker
	r, _, clock := makeRouter(
		map[string]config.ChannelConfig{"first": {MaxOpen: 5}}, map[string]types.Driver{"first": d}, nil,
		func(_ context.Context, alert Breaker) error {
			alerts = append(alerts, alert)
			return nil
		})
	var first []types.Delivery
	for i := 1; i <= 5; i++ {
		result := routeOK(t, r, newWork(fmt.Sprint(i), clock), types.DeliveryDelivered)
		first = append(first, result.Work.Delivery)
	}
	routeOK(t, r, newWork("six", clock), types.DeliveryDeferred)
	if len(alerts) != 1 || !reflect.DeepEqual(alerts[0].Subjects, []string{"six"}) || len(d.requests) != 5 {
		t.Fatalf("initial breaker alerts = %+v, sends = %d", alerts, len(d.requests))
	}
	urgent := newWork("seven", clock)
	urgent.SkipJudge = true
	urgent.Chain = []string{"first"}
	routeOK(t, r, urgent, types.DeliveryDeferred)
	p0 := newWork("eight", clock)
	p0.Escalation.Envelope.P0 = true
	routeOK(t, r, p0, types.DeliveryDelivered)

	clock.Advance(6*time.Hour - time.Minute)
	tickOK(t, r)
	if len(alerts) != 1 {
		t.Fatal("breaker fired early")
	}
	clock.Advance(time.Minute)
	tickOK(t, r)
	if len(alerts) != 2 || !reflect.DeepEqual(alerts[1].Subjects, []string{"seven", "six"}) {
		t.Fatalf("repeat alerts: %+v", alerts)
	}
	for i := 0; i < 2; i++ {
		if err := r.WithdrawDelivery(context.Background(), first[i], "Closed"); err != nil {
			t.Fatal(err)
		}
	}
	tickOK(t, r)
	if len(d.requests) != 7 || d.requests[6].EscalationID != "seven" {
		t.Fatalf("queue did not drain in priority order: sends = %d", len(d.requests))
	}
	if err := r.WithdrawDelivery(context.Background(), first[2], "Closed"); err != nil {
		t.Fatal(err)
	}
	tickOK(t, r)
	if len(d.requests) != 8 || d.requests[7].EscalationID != "six" {
		t.Fatalf("6th request did not drain: sends = %d", len(d.requests))
	}
	clock.Advance(6 * time.Hour)
	tickOK(t, r)
	if len(alerts) != 2 || len(d.withdrawn) != 3 {
		t.Fatalf("empty queue alerted or withdraw lost: %d alerts, %d withdrawals", len(alerts), len(d.withdrawn))
	}
}

func TestTimeoutFindHitAndMiss(t *testing.T) {
	for _, hit := range []bool{true, false} {
		t.Run(fmt.Sprint(hit), func(t *testing.T) {
			d := &fakeDriver{}
			r, store, clock := makeRouter(nil, map[string]types.Driver{"first": d}, nil, nil)
			d.deliver = func(req types.DeliverRequest) (types.DeliverResponse, error) {
				sum := sha256.Sum256([]byte(req.AnswerToken))
				checkpoint := store.saved[req.DeliveryID].Delivery
				if req.AnswerToken == "" || fmt.Sprintf("%x", sum) != checkpoint.AnswerTokenHash ||
					checkpoint.Status != types.DeliveryPending {
					t.Fatalf("send preceded durable token checkpoint: %+v", checkpoint)
				}
				if len(d.requests) == 1 {
					return types.DeliverResponse{}, types.ErrUncertain
				}
				return types.DeliverResponse{Status: types.DeliveryDelivered, Handle: "retried"}, nil
			}
			d.find = func(req types.FindRequest) (types.FindResponse, error) {
				if req.DeliveryID != "example:0" {
					t.Errorf("Find delivery ID = %q", req.DeliveryID)
				}
				var out types.FindResponse
				if hit {
					handle := "created-before-timeout"
					out.Handle = &handle
				}
				return out, nil
			}
			work := newWork("example", clock)
			if hit {
				result := routeOK(t, r, work, types.DeliveryDelivered)
				if result.Work.Delivery.Handle != "created-before-timeout" || len(d.requests) != 1 || d.finds != 1 {
					t.Fatalf("uncertain send was not recovered: %+v", result)
				}
				return
			}
			res := routeOK(t, r, work, types.DeliveryUncertain)
			if res.Work.Delivery.NextRetryAt == nil || res.Work.Delivery.NextRetryAt.Sub(clock.Now()) != 10*time.Minute {
				t.Fatalf("retry not scheduled for ten minutes: %+v", res)
			}
			clock.Advance(10*time.Minute - time.Second)
			tickOK(t, r)
			if len(d.requests) != 1 {
				t.Fatal("sent during uncertainty cooldown")
			}
			clock.Advance(time.Second)
			resumed := tickOK(t, r)
			if len(resumed) != 1 || resumed[0].Work.Delivery.Handle != "retried" || d.finds != 2 ||
				len(d.requests) != 2 || d.requests[0].DeliveryID != d.requests[1].DeliveryID {
				t.Fatalf("did not retry with the same delivery ID: %+v", resumed)
			}
		})
	}
}

func TestSecondTimeoutAdvancesAfterFindMiss(t *testing.T) {
	first := &fakeDriver{deliver: func(types.DeliverRequest) (types.DeliverResponse, error) {
		return types.DeliverResponse{}, types.ErrUncertain
	}}
	last := &fakeDriver{open: make(map[string]bool)}
	r, _, clock := makeRouter(nil, map[string]types.Driver{"first": first, "last": last}, nil, nil)
	w := newWork("example", clock)
	w.Chain = []string{"first", "last"}
	routeOK(t, r, w, types.DeliveryUncertain)
	clock.Advance(10 * time.Minute)
	res := tickOK(t, r)
	if len(res) != 1 || res[0].Work.Delivery.Channel != "last" || len(first.requests) != 2 || len(last.requests) != 1 {
		t.Fatalf("second timeout did not advance: %+v", res)
	}
}

type recoveringPollDriver struct {
	fakeDriver
	calls int
}

func (d *recoveringPollDriver) Poll(_ context.Context, req types.PollRequest) (types.PollResponse, error) {
	d.calls++
	if d.calls == 1 {
		return types.PollResponse{}, types.ErrPermanent
	}
	return types.PollResponse{Results: map[string]types.PollResult{req.Handles[0]: {State: types.PollAnswered, Choice: "Proceed"}}}, nil
}

func TestPollFailureWaitsOnlyOnFailedChannel(t *testing.T) {
	busy := &recoveringPollDriver{}
	r, _, clock := makeRouter(nil, map[string]types.Driver{"busy": busy, "ok": &fakeDriver{open: map[string]bool{"b": true}}}, nil, nil)
	items := []types.Delivery{
		{DeliveryID: "1", Channel: "busy", Handle: "a", Status: types.DeliveryDelivered},
		{DeliveryID: "2", Channel: "ok", Handle: "b", Status: types.DeliveryDelivered},
	}
	for tick := 0; tick <= 61; tick++ {
		got, err := r.PollAll(context.Background(), items)
		if (tick == 0) != (err != nil) || got["2"].State != types.PollOpen {
			t.Fatalf("tick %d: poll = %+v, %v", tick, got, err)
		}
		if tick < 60 && (busy.calls != 1 || len(got) != 1) {
			t.Fatalf("tick %d: retried or settled an unavailable channel", tick)
		}
		if tick >= 60 && (busy.calls != tick-58 || got["1"].Choice != "Proceed") {
			t.Fatalf("tick %d: polling did not resume", tick)
		}
		clock.Advance(time.Second)
	}
}

func TestSubjectDedupeAndPollAll(t *testing.T) {
	d := &fakeDriver{open: make(map[string]bool)}
	r, _, clock := makeRouter(nil, map[string]types.Driver{"first": d}, nil, nil)
	first := routeOK(t, r, newWork("one", clock), types.DeliveryDelivered).Work.Delivery
	secondWork := newWork("two", clock)
	secondWork.Escalation.Envelope.Subject.Key = "one"
	second := routeOK(t, r, secondWork, types.DeliveryDelivered).Work.Delivery
	if first.Handle != second.Handle || len(d.open) != 1 || d.requests[1].ExistingHandle != first.Handle {
		t.Fatalf("two handles created for one subject: %q, %q, %v", first.Handle, second.Handle, d.open)
	}
	d.poll = func(req types.PollRequest) types.PollResponse {
		if !reflect.DeepEqual(req.Handles, []string{first.Handle}) {
			t.Fatalf("unexpected poll handles: %v", req.Handles)
		}
		return types.PollResponse{Results: map[string]types.PollResult{first.Handle: {State: types.PollAnswered, Choice: "Proceed"}}}
	}
	polls, err := r.PollAll(context.Background(), []types.Delivery{first, second})
	if err != nil || polls[first.DeliveryID].Choice != "Proceed" || polls[second.DeliveryID].Choice != "Proceed" {
		t.Fatalf("PollAll = %+v, %v", polls, err)
	}
}

func TestDailyCapAppliesToP0AndDrainsWhenHistoryExpires(t *testing.T) {
	d := &fakeDriver{open: make(map[string]bool)}
	r, _, clock := makeRouter(map[string]config.ChannelConfig{"first": {MaxPer24H: 1}}, map[string]types.Driver{"first": d}, nil, nil)
	routeOK(t, r, newWork("first", clock), types.DeliveryDelivered)
	urgent := newWork("urgent", clock)
	urgent.Escalation.Envelope.P0 = true
	routeOK(t, r, urgent, types.DeliveryDeferred)
	clock.Advance(24 * time.Hour)
	tickOK(t, r)
	if len(d.requests) != 2 {
		t.Fatalf("daily cap did not drain, sends = %d", len(d.requests))
	}
}

func TestDeafAndPermanentSkipTransientRetriesThenFallback(t *testing.T) {
	failureDriver := func(err error) *fakeDriver {
		return &fakeDriver{deliver: func(types.DeliverRequest) (types.DeliverResponse, error) {
			return types.DeliverResponse{}, err
		}}
	}
	deaf, permanent, transient := failureDriver(types.ErrTransient), failureDriver(types.ErrPermanent), failureDriver(types.ErrTransient)
	last := &fakeDriver{open: make(map[string]bool)}
	r, _, clock := makeRouter(map[string]config.ChannelConfig{"deaf": {Home: "offline"}},
		map[string]types.Driver{"deaf": deaf, "reject": permanent, "retry": transient, "last": last},
		deafHome("offline"), nil)
	work := newWork("item", clock)
	work.Chain = []string{"deaf", "reject", "retry", "last"}
	result := routeOK(t, r, work, types.DeliveryPending)
	if len(deaf.requests) != 0 || len(permanent.requests) != 1 || result.Work.Delivery.ChainIndex != 2 {
		t.Fatalf("failed to skip immediately: %+v", result)
	}
	for i, delay := range []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute} {
		if result.Work.Delivery.NextRetryAt.Sub(clock.Now()) != delay {
			t.Fatalf("attempt %d retry incorrectly scheduled: %+v", i+1, result)
		}
		clock.Advance(delay)
		resumed := tickOK(t, r)
		if len(resumed) != 1 {
			t.Fatalf("attempt %d did not run: %+v", i+2, resumed)
		}
		result = resumed[0]
	}
	if len(transient.requests) != 5 || len(last.requests) != 1 || result.Work.Delivery.ChainIndex != 3 ||
		result.Work.Delivery.Status != types.DeliveryDelivered {
		t.Fatalf("chain did not advance after 5 attempts: %+v", result)
	}
}

func TestLocalNotifySetsRequestNotice(t *testing.T) {
	d := &fakeDriver{open: make(map[string]bool)}
	r, _, _ := makeRouter(map[string]config.ChannelConfig{"anx": {Driver: "anx", Home: "*"}}, map[string]types.Driver{"anx": d}, nil, nil)
	const notice = "Alert: chain_exhausted\nError: timeout"
	_, err := r.Notify(context.Background(), "anx", types.DeliverRequest{
		DeliveryID: "notify-1",
		Envelope:   types.Envelope{Project: "default", Question: "Ship?"},
	}, notice)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.requests) != 1 || d.requests[0].Notice != notice || !d.requests[0].Notification {
		t.Fatalf("local notify did not propagate Notice: %+v", d.requests)
	}
}

func TestHumanByClampsAgentDeadlineToChannelTTL(t *testing.T) {
	d := &fakeDriver{open: make(map[string]bool)}
	r, _, clock := makeRouter(map[string]config.ChannelConfig{
		"anx":   {Driver: "anx", Home: "*"},
		"short": {Driver: "anx", Home: "*", MinHumanTTL: "0s"},
		"exec":  {Driver: "exec", Home: "*"},
	}, map[string]types.Driver{"anx": d, "short": d, "exec": d}, nil, nil)
	deadline := clock.Now().Add(10 * time.Minute)
	for _, channel := range []string{"anx", "short", "exec"} {
		if _, err := r.Notify(context.Background(), channel, types.DeliverRequest{
			DeliveryID: channel, Envelope: types.Envelope{Project: "sample", Question: "Ship?", Deadline: &deadline},
		}, ""); err != nil {
			t.Fatal(err)
		}
	}
	if len(d.requests) != 3 {
		t.Fatalf("requests = %+v", d.requests)
	}
	if by := d.requests[0].HumanBy; by == nil || by.Before(clock.Now().Add(24*time.Hour)) {
		t.Fatalf("anx human_by = %v, want at least 24h out", by)
	}
	for _, req := range d.requests[1:] {
		if req.HumanBy == nil || !req.HumanBy.Equal(deadline) {
			t.Fatalf("%s human_by = %v, want the agent deadline", req.DeliveryID, req.HumanBy)
		}
	}
	late := clock.Now().Add(72 * time.Hour)
	if by := humanBy(config.ChannelConfig{Driver: "anx"}, types.Envelope{Deadline: &late}, clock.Now()); by == nil || !by.Equal(late) {
		t.Fatalf("a later agent deadline must win: %v", by)
	}
}
