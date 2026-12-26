package api_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/api"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const goodEnvelope = `{"idempotency_key":"req-1","project":"default","question":"Proceed?"}`
const answerToken = "test-answer-credential"

type service struct {
	api.Service
	mu       sync.Mutex
	current  types.Escalation
	decision api.DecideRequest
	reads    chan struct{}
	actions  map[string]string
	rule     types.Precedent
}

func (s *service) Submit(_ context.Context, envelope types.Envelope) (types.Escalation, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if envelope.Project != "default" {
		return types.Escalation{}, false, fmt.Errorf("%w: unknown project", api.ErrInvalid)
	}
	if s.current.ID != "" {
		got, _ := envelope.CanonicalHash()
		want, _ := s.current.Envelope.CanonicalHash()
		if got != want {
			return types.Escalation{}, false, api.ErrIdempotencyConflict
		}
		return s.current, false, nil
	}
	s.current = types.Escalation{ID: "node-1", State: types.StateReceived, Envelope: envelope}
	return s.current, true, nil
}

func (s *service) Get(_ context.Context, id string) (types.Escalation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reads != nil {
		select {
		case s.reads <- struct{}{}:
		default:
		}
	}
	if s.current.ID != id {
		return types.Escalation{}, api.ErrNotFound
	}
	return s.current, nil
}

func (s *service) Decide(_ context.Context, req api.DecideRequest) (api.DecideResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if req.Token != answerToken || req.ID != s.current.ID {
		return api.DecideResult{}, api.ErrForbidden
	}
	if s.current.State == types.StateClosed {
		return api.DecideResult{}, api.ErrConflict
	}
	s.decision = req
	s.current.State = types.StateClosed
	s.current.Closed = &types.ClosedInfo{State: types.ClosedResolved, Text: req.Text, Choice: req.Choice}
	current := s.current
	return api.DecideResult{Escalation: &current}, nil
}

func (s *service) Withdraw(_ context.Context, id, reason string) error {
	return s.action("withdraw", id)
}

func (s *service) ListRules(context.Context) ([]types.Precedent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return []types.Precedent{s.rule}, nil
}

func (s *service) AddRule(_ context.Context, req api.AddRuleRequest) (types.Precedent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rule = types.Precedent{ID: "rule-1", RuleText: req.RuleText, Project: req.Project, Active: true}
	return s.rule, nil
}

func (s *service) ExpireRule(_ context.Context, id string) error {
	return s.action("expire", id)
}

func (*service) Report(_ context.Context, date time.Time) (api.Report, error) {
	return api.Report{Date: date.Format(time.DateOnly)}, nil
}

func (*service) Status(context.Context) (types.PeerStatus, error) {
	return types.PeerStatus{Node: "node"}, nil
}

func (s *service) SetMode(_ context.Context, project, mode string) error {
	return s.action("mode", project+"="+mode)
}

func (s *service) RetryCallback(_ context.Context, id string) error {
	return s.action("retry", id)
}

func (s *service) DropCallback(_ context.Context, id string) error {
	return s.action("drop", id)
}

func (s *service) action(name, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.actions[name] = value
	return nil
}

func start(t *testing.T, svc api.Service) (*httptest.Server, *api.Client) {
	t.Helper()
	server := httptest.NewServer(api.NewHandler(svc))
	t.Cleanup(server.Close)
	client, err := api.NewClient(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	return server, client
}

func post(t *testing.T, url, body string, want int) string {
	t.Helper()
	res, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != want {
		t.Fatalf("POST %s = %d %s, want %d (%v)", url, res.StatusCode, data, want, err)
	}
	return string(data)
}

func TestSubmitAndDecide(t *testing.T) {
	svc := new(service)
	server, client := start(t, svc)
	intake := server.URL + "/v1/escalations"
	post(t, intake, goodEnvelope, 201)
	post(t, intake, "{ "+goodEnvelope[1:], 200)
	conflict := post(t, intake, strings.Replace(goodEnvelope, "Proceed?", "Hold?", 1), 409)
	if !strings.Contains(conflict, "idempotency_conflict") {
		t.Fatalf("missing conflict reason: %s", conflict)
	}
	post(t, intake, `{"project":"default"}`, 400)
	post(t, intake, strings.Replace(goodEnvelope, "default", "unknown", 1), 400)
	post(t, intake, strings.Repeat(" ", types.MaxEnvelopeBytes-len(goodEnvelope))+goodEnvelope, 200)
	post(t, intake, strings.Repeat(" ", types.MaxEnvelopeBytes-len(goodEnvelope)+1)+goodEnvelope, 413)
	post(t, intake, strings.Replace(goodEnvelope, "Proceed?", strings.Repeat("x", types.MaxQuestionBytes+1), 1), 413)

	decide := server.URL + "/v1/decide"
	post(t, decide, `{"id":"node-1","choice":"approve","remember":"A rule"}`, 401)
	body := post(t, decide, `{"id":"node-1","choice":"approve","token":"bad-credential","remember":"A rule"}`, 403)
	if strings.Contains(body, "bad-credential") {
		t.Fatalf("answer token leaked in response: %s", body)
	}
	if current, err := client.Get(t.Context(), "node-1", 0); err != nil || current.State != types.StateReceived {
		t.Fatalf("invalid token mutated escalation: %+v, %v", current, err)
	}
	req := api.DecideRequest{ID: "node-1", Token: answerToken, Choice: "approve", Text: "Proceed", By: "member", Remember: "Routine updates may proceed", RememberDays: 90}
	result, err := client.Decide(t.Context(), req)
	if err != nil || result.Closed == nil || result.Closed.Text != req.Text {
		t.Fatalf("Decide = %+v, %v", result, err)
	}
	svc.mu.Lock()
	got := svc.decision
	svc.mu.Unlock()
	if got != req {
		t.Fatalf("decision request = %+v, want %+v", got, req)
	}
	if _, err := client.Decide(t.Context(), req); !errors.Is(err, api.ErrConflict) {
		t.Fatalf("second decision = %v", err)
	}
}

func TestLongPoll(t *testing.T) {
	svc := &service{
		current: types.Escalation{ID: "node-1", State: types.StateDelivered},
		reads:   make(chan struct{}, 1),
	}
	_, client := start(t, svc)
	begin := time.Now()
	current, err := client.Get(t.Context(), "node-1", 40*time.Millisecond)
	if err != nil || current.State != types.StateDelivered || time.Since(begin) < 35*time.Millisecond {
		t.Fatalf("timed long poll = %+v, %v after %s", current, err, time.Since(begin))
	}
	<-svc.reads
	type result struct {
		value types.Escalation
		err   error
	}
	done := make(chan result, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	go func() {
		value, err := client.Get(ctx, "node-1", api.MaxWait)
		done <- result{value, err}
	}()
	select {
	case <-svc.reads:
	case got := <-done:
		t.Fatalf("poll returned before first read: %+v", got)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case got := <-done:
		t.Fatalf("open escalation returned before close: %+v", got)
	default:
	}
	svc.mu.Lock()
	svc.current.State = types.StateClosed
	svc.current.Closed = &types.ClosedInfo{State: types.ClosedResolved}
	svc.mu.Unlock()
	got := <-done
	if got.err != nil || got.value.Closed == nil {
		t.Fatalf("long poll did not observe close: %+v", got)
	}
}

func TestAdministrativeRoutes(t *testing.T) {
	svc := &service{actions: make(map[string]string)}
	_, client := start(t, svc)
	ctx := t.Context()
	rule, err := client.AddRule(ctx, api.AddRuleRequest{Project: "default", RuleText: "Allow routine updates"})
	if err != nil || rule.ID == "" {
		t.Fatalf("AddRule = %+v, %v", rule, err)
	}
	rules, err := client.ListRules(ctx)
	if err != nil || len(rules) != 1 || rules[0].RuleText != rule.RuleText {
		t.Fatalf("ListRules = %+v, %v", rules, err)
	}
	for _, err := range []error{
		client.ExpireRule(ctx, rule.ID),
		client.Withdraw(ctx, "node-1"),
		client.SetMode(ctx, "default", "shadow"),
		client.RetryCallback(ctx, "node-1:closed"),
		client.DropCallback(ctx, "node-1:closed"),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	svc.mu.Lock()
	defer svc.mu.Unlock()
	for action, want := range map[string]string{"expire": rule.ID, "withdraw": "node-1", "mode": "default=shadow", "retry": "node-1:closed", "drop": "node-1:closed"} {
		if svc.actions[action] != want {
			t.Errorf("%s = %q, want %q", action, svc.actions[action], want)
		}
	}
	if report, err := client.Report(ctx, "2025-01-01"); err != nil || report.Date != "2025-01-01" {
		t.Fatalf("Report = %+v, %v", report, err)
	}
	if status, err := client.Status(ctx); err != nil || status.Node != "node" {
		t.Fatalf("Status = %+v, %v", status, err)
	}
	if health, err := client.Health(ctx); err != nil || !health.OK {
		t.Fatalf("Health = %+v, %v", health, err)
	}
}

func TestLoopbackAndUnreachable(t *testing.T) {
	if _, err := api.NewClient("example.com:7465"); err == nil {
		t.Fatal("nonlocal address accepted")
	}
	handler := api.NewHandler(new(service))
	for _, target := range []struct{ host, origin string }{
		{"example.com", ""},
		{"127.0.0.1", "http://example.com"},
	} {
		req := httptest.NewRequest(http.MethodPost, "http://"+target.host+"/v1/escalations", strings.NewReader(goodEnvelope))
		req.Header.Set("Origin", target.origin)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != 403 {
			t.Errorf("request with host/origin %+v got %d", target, rec.Code)
		}
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	client, err := api.NewClient(address)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Health(t.Context()); !errors.Is(err, api.ErrUnreachable) {
		t.Fatalf("Health on closed listener = %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := client.Health(ctx); !errors.Is(err, context.Canceled) || errors.Is(err, api.ErrUnreachable) {
		t.Fatalf("Health with canceled context = %v", err)
	}
}

func TestWithdrawAcceptsChunkedEmptyBodyAndNewURLClientRejectsForceQuery(t *testing.T) {
	svc := &service{actions: make(map[string]string)}
	handler := api.NewHandler(svc)

	// Simulate chunked empty body (ContentLength == -1, immediate EOF).
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/v1/escalations/node-chunked/withdraw", io.NopCloser(strings.NewReader("")))
	req.ContentLength = -1
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("chunked empty withdraw = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if svc.actions["withdraw"] != "node-chunked" {
		t.Fatalf("withdraw action = %q, want node-chunked", svc.actions["withdraw"])
	}

	// Malformed JSON body must still fail with 400.
	bad := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/v1/escalations/node-bad/withdraw", io.NopCloser(strings.NewReader("{")))
	bad.ContentLength = -1
	recBad := httptest.NewRecorder()
	handler.ServeHTTP(recBad, bad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("malformed withdraw = %d, want 400", recBad.Code)
	}

	// NewURLClient must reject bare trailing '?' (ForceQuery) on both http and https.
	for _, raw := range []string{"https://acdm.example.com?", "http://127.0.0.1:7465?"} {
		if _, err := api.NewURLClient(raw); err == nil {
			t.Errorf("NewURLClient(%q) unexpectedly succeeded", raw)
		}
	}
}

type closeAtDeadlineService struct {
	service
	calls int
}

func (s *closeAtDeadlineService) Get(ctx context.Context, id string) (types.Escalation, error) {
	s.mu.Lock()
	s.calls++
	call := s.calls
	s.mu.Unlock()
	if call == 1 {
		return types.Escalation{ID: id, State: types.StateDelivered}, nil
	}
	<-ctx.Done()
	return types.Escalation{
		ID:     id,
		State:  types.StateClosed,
		Closed: &types.ClosedInfo{State: types.ClosedResolved, Choice: "approve"},
	}, nil
}

func TestLongPollReturnsClosedSnapshotAtDeadline(t *testing.T) {
	_, client := start(t, &closeAtDeadlineService{})
	got, err := client.Get(t.Context(), "node-1", 300*time.Millisecond)
	if err != nil {
		t.Fatalf("Get = %v", err)
	}
	if got.State != types.StateClosed || got.Closed == nil || got.Closed.Choice != "approve" {
		t.Fatalf("long poll discarded closed snapshot at deadline: %+v", got)
	}
}

func TestClientEscapesDotPathSegments(t *testing.T) {
	svc := &service{actions: make(map[string]string)}
	_, client := start(t, svc)
	for _, id := range []string{".", ".."} {
		if _, err := client.Get(t.Context(), id, 0); !errors.Is(err, api.ErrNotFound) {
			t.Errorf("Get(%q) = %v, want ErrNotFound (not redirect)", id, err)
		}
		if err := client.Withdraw(t.Context(), id); err != nil {
			t.Errorf("Withdraw(%q) = %v, want nil", id, err)
		}
		svc.mu.Lock()
		got := svc.actions["withdraw"]
		svc.mu.Unlock()
		if got != id {
			t.Errorf("Withdraw(%q) reached handler as %q", id, got)
		}
	}
}
