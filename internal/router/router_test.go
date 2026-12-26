package router

import (
	"context"
	"errors"
	"fmt"
	"github.com/Git-on-my-level/agent-condom/internal/driver"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

type localMemoryStore struct {
	handles map[string]string
	sent    map[string][]time.Time
	inUse   map[string]bool
}

func newLocalMemoryStore() *localMemoryStore {
	return &localMemoryStore{
		handles: make(map[string]string),
		sent:    make(map[string][]time.Time),
		inUse:   make(map[string]bool),
	}
}

func (s *localMemoryStore) GetEscalation(context.Context, string) (types.Escalation, error) {
	return types.Escalation{}, nil
}

func (s *localMemoryStore) ActiveHandle(_ context.Context, channel, key string) (string, error) {
	return s.handles[channel+"\x00"+key], nil
}

func (s *localMemoryStore) SentSince(_ context.Context, channel string, cutoff time.Time, _ string) (int, error) {
	n := 0
	for _, at := range s.sent[channel] {
		if !at.Before(cutoff) {
			n++
		}
	}
	return n, nil
}

func (s *localMemoryStore) HandleInUse(_ context.Context, channel, handle, _ string) (bool, error) {
	return s.inUse[channel+"\x00"+handle], nil
}

type fakeDriver struct {
	open      map[string]bool
	find      func(types.FindRequest) (types.FindResponse, error)
	poll      func(types.PollRequest) types.PollResponse
	withdrawn []types.WithdrawRequest
	requests  []types.DeliverRequest
}

func (d *fakeDriver) Deliver(_ context.Context, req types.DeliverRequest) (types.DeliverResponse, error) {
	d.requests = append(d.requests, req)
	handle := req.ExistingHandle
	if handle == "" {
		handle = "handle-" + req.DeliveryID
	}
	d.open[handle] = true
	return types.DeliverResponse{Status: types.DeliveryDelivered, Handle: handle}, nil
}

func (d *fakeDriver) Find(_ context.Context, req types.FindRequest) (types.FindResponse, error) {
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

func makeLocalRouter(channels map[string]config.ChannelConfig, drivers map[string]types.Driver) (*Router, *localMemoryStore, *types.FakeClock) {
	store := newLocalMemoryStore()
	clock := types.NewFakeClock(time.Unix(3600, 0))
	cfg := &config.Config{Channels: channels, Projects: map[string]config.ProjectConfig{
		"sample": {Routes: []config.Route{{Chain: []string{"first"}}}},
	}}
	return NewLocal("local", cfg, drivers, store, clock), store, clock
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
	r, _, clock := makeLocalRouter(nil, map[string]types.Driver{"busy": busy, "ok": &fakeDriver{open: map[string]bool{"b": true}}})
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
	r, store, _ := makeLocalRouter(map[string]config.ChannelConfig{"first": {Home: "*"}}, map[string]types.Driver{"first": d})
	env := types.Envelope{Project: "sample", Question: "Choose an action", Subject: &types.Subject{Key: "one"}}
	first, err := r.Deliver(context.Background(), "first", types.DeliverRequest{DeliveryID: "one:0", EscalationID: "one", Envelope: env}, "")
	if err != nil || first.Status != types.DeliveryDelivered {
		t.Fatalf("first deliver = %+v, %v", first, err)
	}
	store.handles["first\x00one"] = first.Handle
	second, err := r.Deliver(context.Background(), "first", types.DeliverRequest{DeliveryID: "two:0", EscalationID: "two", Envelope: env}, "")
	if err != nil || first.Handle != second.Handle || len(d.open) != 1 || d.requests[1].ExistingHandle != first.Handle {
		t.Fatalf("two handles created for one subject: %+v, %+v, %v, %v", first, second, d.open, err)
	}
	d.poll = func(req types.PollRequest) types.PollResponse {
		if !reflect.DeepEqual(req.Handles, []string{first.Handle}) {
			t.Fatalf("unexpected poll handles: %v", req.Handles)
		}
		return types.PollResponse{Results: map[string]types.PollResult{first.Handle: {State: types.PollAnswered, Choice: "Proceed"}}}
	}
	polls, err := r.PollAll(context.Background(), []types.Delivery{
		{DeliveryID: "one:0", Channel: "first", Handle: first.Handle, Status: types.DeliveryDelivered},
		{DeliveryID: "two:0", Channel: "first", Handle: second.Handle, Status: types.DeliveryDelivered},
	})
	if err != nil || polls["one:0"].Choice != "Proceed" || polls["two:0"].Choice != "Proceed" {
		t.Fatalf("PollAll = %+v, %v", polls, err)
	}
}

func TestLocalAdmissionCapsAndUnavailableDriver(t *testing.T) {
	d := &fakeDriver{open: make(map[string]bool)}
	r, store, clock := makeLocalRouter(map[string]config.ChannelConfig{
		"capped": {Home: "*", MaxOpen: 1, MaxPer24H: 2},
	}, map[string]types.Driver{"capped": d})
	ctx := context.Background()
	req := types.DeliverRequest{
		DeliveryID: "d1", EscalationID: "e1",
		Envelope: types.Envelope{Project: "sample", Question: "First"},
	}
	out, err := r.Deliver(ctx, "capped", req, "")
	if err != nil || out.Status != types.DeliveryDelivered {
		t.Fatalf("first deliver = %+v, %v", out, err)
	}
	store.sent["capped"] = append(store.sent["capped"], clock.Now())

	// Second non-P0 ask defers on max_open; P0 bypasses max_open.
	req2 := types.DeliverRequest{DeliveryID: "d2", EscalationID: "e2", Envelope: types.Envelope{Project: "sample", Question: "Second"}}
	out, err = r.Deliver(ctx, "capped", req2, "")
	if err != nil || out.Status != types.DeliveryDeferred || out.DeferredBy != "max_open" {
		t.Fatalf("max_open deliver = %+v, %v", out, err)
	}
	req2.Envelope.P0 = true
	out, err = r.Deliver(ctx, "capped", req2, "")
	if err != nil || out.Status != types.DeliveryDelivered {
		t.Fatalf("p0 deliver = %+v, %v", out, err)
	}
	store.sent["capped"] = append(store.sent["capped"], clock.Now())

	// Daily cap applies even to P0, and clears once 24h pass.
	req3 := types.DeliverRequest{DeliveryID: "d3", EscalationID: "e3", Envelope: types.Envelope{Project: "sample", Question: "Third", P0: true}}
	out, err = r.Deliver(ctx, "capped", req3, "")
	if err != nil || out.Status != types.DeliveryDeferred || out.DeferredBy != "max_per_24h" {
		t.Fatalf("max_per_24h deliver = %+v, %v", out, err)
	}
	clock.Advance(24*time.Hour + time.Second)
	out, err = r.Deliver(ctx, "capped", req3, "")
	if err != nil || out.Status != types.DeliveryDelivered {
		t.Fatalf("deliver after 24h = %+v, %v", out, err)
	}

	// Find and Withdraw honor missing drivers and shared-handle guards.
	foundHandle := "found-1"
	d.find = func(types.FindRequest) (types.FindResponse, error) {
		return types.FindResponse{Handle: &foundHandle}, nil
	}
	if found, err := r.Find(ctx, "capped", types.FindRequest{DeliveryID: "d1"}); err != nil || found.Handle == nil || *found.Handle != foundHandle {
		t.Fatalf("Find = %+v, %v", found, err)
	}
	store.inUse["capped\x00handle-d1"] = true
	if err := r.Withdraw(ctx, "capped", types.WithdrawRequest{Handle: "handle-d1", DeliveryID: "d1"}); err != nil || len(d.withdrawn) != 0 {
		t.Fatalf("shared handle should not withdraw: %v, %+v", err, d.withdrawn)
	}
	if _, err := r.Find(ctx, "missing", types.FindRequest{DeliveryID: "d1"}); !errors.Is(err, types.ErrPermanent) {
		t.Fatalf("Find missing driver = %v, want ErrPermanent", err)
	}
}

func TestLocalNotifySetsRequestNotice(t *testing.T) {
	d := &fakeDriver{open: make(map[string]bool)}
	r, _, _ := makeLocalRouter(map[string]config.ChannelConfig{"anx": {Driver: "anx", Home: "*"}}, map[string]types.Driver{"anx": d})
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
	r, _, clock := makeLocalRouter(map[string]config.ChannelConfig{
		"anx":   {Driver: "anx", Home: "*"},
		"short": {Driver: "anx", Home: "*", MinHumanTTL: "0s"},
		"exec":  {Driver: "exec", Home: "*"},
	}, map[string]types.Driver{"anx": d, "short": d, "exec": d})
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
	if by := (config.ChannelConfig{Driver: "anx"}).HumanBy(&late, clock.Now()); by == nil || !by.Equal(late) {
		t.Fatalf("a later agent deadline must win: %v", by)
	}
}

func TestLocalNotifyDoesNotDuplicateInboxNoticeAndPreservesTemplate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "inbox")
	ch := config.ChannelConfig{
		Driver:  "inbox",
		Home:    "*",
		Options: map[string]any{"dir": dir, "_channel": "inbox", "packet_template": "Custom: {{.Envelope.Question}}"},
	}
	inbox, err := driver.NewDriver(ch, driver.Dependencies{Clock: types.NewFakeClock(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))})
	if err != nil {
		t.Fatal(err)
	}
	r, _, _ := makeLocalRouter(map[string]config.ChannelConfig{"inbox": ch}, map[string]types.Driver{"inbox": inbox})
	const notice = "Alert: breaker\nchannel anx at capacity"
	if _, err := r.Notify(context.Background(), "inbox", types.DeliverRequest{
		DeliveryID: "alert-inbox-1", EscalationID: "esc-1",
		Envelope: types.Envelope{Project: "sample", Question: "Ship?"},
	}, notice); err != nil {
		t.Fatal(err)
	}
	items, err := driver.ReadInboxItems(dir)
	if err != nil || len(items) != 1 {
		t.Fatalf("ReadInboxItems = %+v, %v", items, err)
	}
	if n := strings.Count(items[0].Packet, notice); n != 1 {
		t.Fatalf("notice appeared %d times in inbox packet:\n%s", n, items[0].Packet)
	}
	if !strings.Contains(items[0].Packet, "Custom: Ship?") {
		t.Fatalf("inbox packet lost packet_template:\n%s", items[0].Packet)
	}
}

type openCountErrDriver struct {
	fakeDriver
	openCalls int
	openErr   error
}

func (d *openCountErrDriver) OpenCount(context.Context, types.OpenCountRequest) (types.OpenCountResponse, error) {
	d.openCalls++
	if d.openErr != nil {
		return types.OpenCountResponse{}, d.openErr
	}
	return types.OpenCountResponse{Open: len(d.open)}, nil
}

func TestLocalAdmissionOpenCountTimeoutIsTransientAndSkippedForReusedHandle(t *testing.T) {
	d := &openCountErrDriver{
		fakeDriver: fakeDriver{open: make(map[string]bool)},
		openErr:    fmt.Errorf("%w: timeout", types.ErrUncertain),
	}
	r, store, _ := makeLocalRouter(
		map[string]config.ChannelConfig{"capped": {Home: "*", MaxOpen: 1}},
		map[string]types.Driver{"capped": d},
	)
	env := types.Envelope{Project: "sample", Question: "Proceed?", Subject: &types.Subject{Key: "sub-1"}}
	_, err := r.Deliver(context.Background(), "capped", types.DeliverRequest{DeliveryID: "d1", EscalationID: "e1", Envelope: env}, "")
	if !errors.Is(err, types.ErrTransient) || errors.Is(err, types.ErrUncertain) {
		t.Fatalf("OpenCount timeout error = %v, want ErrTransient (and not ErrUncertain)", err)
	}

	// Reusing an active handle skips the redundant OpenCount call completely.
	d.open["existing-h"] = true
	store.handles["capped\x00sub-1"] = "existing-h"
	d.openCalls = 0
	out, err := r.Deliver(context.Background(), "capped", types.DeliverRequest{DeliveryID: "d2", EscalationID: "e2", Envelope: env}, "")
	if err != nil || out.Status != types.DeliveryDelivered || d.openCalls != 0 {
		t.Fatalf("reused handle deliver = %+v, err=%v, openCalls=%d", out, err, d.openCalls)
	}
}

func TestEscalationChainClonesBypassSlice(t *testing.T) {
	noJudge := false
	rules := []config.Route{{Judge: &noJudge, Chain: []string{"primary", "fallback"}}}
	chain := EscalationChain(rules, types.Envelope{Project: "default", Question: "Q"}, types.Judged{Outcome: types.OutcomeEscalate})
	if len(chain) != 2 || chain[0] != "primary" {
		t.Fatalf("chain = %v", chain)
	}
	chain[0] = "mutated"
	if rules[0].Chain[0] != "primary" {
		t.Fatalf("EscalationChain aliased config route slice: %v", rules[0].Chain)
	}
}

type pollErrDriver struct {
	fakeDriver
	pollFn func(context.Context, types.PollRequest) (types.PollResponse, error)
}

func (d *pollErrDriver) Poll(ctx context.Context, req types.PollRequest) (types.PollResponse, error) {
	return d.pollFn(ctx, req)
}

func TestLocalAdmissionRawOpenCountDeadlineAndActiveHandlePollDeadline(t *testing.T) {
	// Raw context.DeadlineExceeded from OpenCount remaps to ErrTransient.
	d := &openCountErrDriver{
		fakeDriver: fakeDriver{open: make(map[string]bool)},
		openErr:    context.DeadlineExceeded,
	}
	r, _, _ := makeLocalRouter(
		map[string]config.ChannelConfig{"capped": {Home: "*", MaxOpen: 1}},
		map[string]types.Driver{"capped": d},
	)
	env := types.Envelope{Project: "sample", Question: "Proceed?"}
	if _, err := r.Deliver(context.Background(), "capped", types.DeliverRequest{DeliveryID: "d1", EscalationID: "e1", Envelope: env}, ""); !errors.Is(err, types.ErrTransient) || errors.Is(err, types.ErrUncertain) {
		t.Fatalf("raw DeadlineExceeded OpenCount = %v, want ErrTransient (not ErrUncertain)", err)
	}

	// A Poll timeout while verifying an active handle aborts before Deliver with ErrTransient.
	pd := &pollErrDriver{
		fakeDriver: fakeDriver{open: map[string]bool{"h-1": true}},
		pollFn: func(ctx context.Context, _ types.PollRequest) (types.PollResponse, error) {
			<-ctx.Done()
			return types.PollResponse{}, ctx.Err()
		},
	}
	r2, st2, _ := makeLocalRouter(
		map[string]config.ChannelConfig{"chat": {Home: "*"}},
		map[string]types.Driver{"chat": pd},
	)
	st2.handles["chat\x00sub-1"] = "h-1"
	callCtx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer cancel()
	envSub := types.Envelope{Project: "sample", Question: "Follow-up?", Subject: &types.Subject{Key: "sub-1"}}
	if _, err := r2.Deliver(callCtx, "chat", types.DeliverRequest{DeliveryID: "d2", EscalationID: "e2", Envelope: envSub}, ""); !errors.Is(err, types.ErrTransient) || errors.Is(err, types.ErrUncertain) {
		t.Fatalf("Poll deadline during activeHandle = %v, want ErrTransient", err)
	}
	if len(pd.requests) != 0 {
		t.Fatalf("Deliver called %d times after Poll deadline, want 0", len(pd.requests))
	}

	// A non-context Poll error still reuses the stored handle.
	pd.pollFn = func(context.Context, types.PollRequest) (types.PollResponse, error) {
		return types.PollResponse{}, types.ErrPermanent
	}
	out, err := r2.Deliver(context.Background(), "chat", types.DeliverRequest{DeliveryID: "d3", EscalationID: "e3", Envelope: envSub}, "")
	if err != nil || out.Handle != "h-1" || len(pd.requests) != 1 || pd.requests[0].ExistingHandle != "h-1" {
		t.Fatalf("non-context Poll error deliver = %+v, err=%v, reqs=%+v", out, err, pd.requests)
	}
}

func TestPollAllStopsOnCanceledContextInDeterministicOrder(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var polled []string
	alpha := &pollErrDriver{
		fakeDriver: fakeDriver{open: map[string]bool{"h-a": true}},
		pollFn: func(context.Context, types.PollRequest) (types.PollResponse, error) {
			polled = append(polled, "alpha")
			cancel()
			return types.PollResponse{Results: map[string]types.PollResult{"h-a": {State: types.PollOpen}}}, nil
		},
	}
	beta := &pollErrDriver{
		fakeDriver: fakeDriver{open: map[string]bool{"h-b": true}},
		pollFn: func(context.Context, types.PollRequest) (types.PollResponse, error) {
			polled = append(polled, "beta")
			return types.PollResponse{Results: map[string]types.PollResult{"h-b": {State: types.PollOpen}}}, nil
		},
	}
	r, _, _ := makeLocalRouter(
		map[string]config.ChannelConfig{"alpha": {Home: "*"}, "beta": {Home: "*"}},
		map[string]types.Driver{"alpha": alpha, "beta": beta},
	)
	got, err := r.PollAll(ctx, []types.Delivery{
		{DeliveryID: "d-b", Channel: "beta", Handle: "h-b", Status: types.DeliveryDelivered},
		{DeliveryID: "d-a", Channel: "alpha", Handle: "h-a", Status: types.DeliveryDelivered},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("PollAll(canceled) err = %v, want context.Canceled", err)
	}
	if !reflect.DeepEqual(polled, []string{"alpha"}) {
		t.Fatalf("polled channels = %v, want [alpha] only", polled)
	}
	if got["d-a"].State != types.PollOpen {
		t.Fatalf("PollAll partial results = %+v, want d-a open", got)
	}
}
