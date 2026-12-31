package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/api"
	"github.com/Git-on-my-level/agent-condom/internal/cli"
	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/replay"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const envelope = `{"idempotency_key":"req-1","project":"default","question":"Proceed?"}`

type fakeClient struct {
	cli.Client
	decision api.DecideRequest
	current  types.Escalation
	err      error
}

func (f *fakeClient) Submit(context.Context, types.Envelope) (types.Escalation, bool, error) {
	return f.current, true, f.err
}

func (f *fakeClient) Get(ctx context.Context, _ string, _ time.Duration) (types.Escalation, error) {
	<-ctx.Done()
	return types.Escalation{}, ctx.Err()
}

func (f *fakeClient) Decide(_ context.Context, req api.DecideRequest) (api.DecideResult, error) {
	f.decision = req
	return api.DecideResult{Escalation: &f.current}, f.err
}

func run(t *testing.T, args []string, input string, deps cli.Deps) (int, string, string) {
	t.Helper()
	var out, stderr bytes.Buffer
	deps.In, deps.Out, deps.Err = strings.NewReader(input), &out, &stderr
	code := cli.Run(t.Context(), args, deps)
	return code, out.String(), stderr.String()
}

func TestAskExitCodes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state types.ClosedState
		err   error
		code  int
		msg   string
	}{
		{name: "auto answer", state: types.ClosedAutoAnswered},
		{name: "human answer", state: types.ClosedResolved},
		{name: "bounced", state: types.ClosedBounced, code: 3},
		{name: "pending", code: 4, msg: ""},
		{name: "unreachable", err: fmt.Errorf("submit: %w", api.ErrUnreachable), code: 5, msg: `{"code":"unreachable","message":"acdm node unreachable. Proceed only with a reversible default. If no reversible default is available, hold until the node returns.","retryable":true,"write_sent":false,"next":"acdm doctor"}` + "\n"},
		{name: "server error", err: errors.New("invalid request"), code: 1, msg: `{"code":"failed","message":"invalid request","retryable":false,"write_sent":false}` + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeClient{current: types.Escalation{ID: "node-1", State: types.StateDelivered}, err: tc.err}
			if tc.state != "" {
				f.current.State = types.StateClosed
				f.current.Closed = &types.ClosedInfo{State: tc.state, Text: "Proceed"}
			}
			code, out, stderr := run(t, []string{"ask", "--wait=2ms"}, envelope, cli.Deps{Client: f})
			if code != tc.code || stderr != tc.msg {
				t.Errorf("ask = %d, stderr %q, want %d, %q", code, stderr, tc.code, tc.msg)
			}
			if tc.err == nil && !strings.Contains(out, `"id":"node-1"`) {
				t.Errorf("missing escalation receipt: %s", out)
			}
		})
	}
}

func TestAskWaitAcceptsSeparateDuration(t *testing.T) {
	pending := &fakeClient{current: types.Escalation{ID: "node-1", State: types.StateDelivered}}
	code, out, stderr := run(t, []string{"ask", "--file", "-", "--wait", "2ms"}, envelope, cli.Deps{Client: pending})
	if code != 4 || stderr != "" || !strings.Contains(out, `"next":"acdm await node-1"`) {
		t.Fatalf("ask --wait 2ms = %d, %s", code, stderr)
	}
	closed := &fakeClient{current: types.Escalation{ID: "node-1", State: types.StateClosed, Closed: &types.ClosedInfo{State: types.ClosedAutoAnswered, Text: "Proceed"}}}
	for _, args := range [][]string{
		{"ask", "--file", "-", "--wait", "5s"},
		{"ask", "-wait", "5s", "--file", "-"},
		{"ask", "--wait", "true", "--file", "-"},
		{"ask", "--wait", "--file", "-"},
	} {
		if code, _, stderr := run(t, args, envelope, cli.Deps{Client: closed}); code != 0 {
			t.Errorf("%v = %d, %s", args, code, stderr)
		}
	}
	if code, _, stderr := run(t, []string{"ask", "--file", "-", "--wait", "5s", "extra.json"}, envelope, cli.Deps{Client: closed}); code != 2 || !strings.Contains(stderr, "give one envelope file") {
		t.Errorf("duration plus a file argument = %d, %s", code, stderr)
	}
	// Value flags (--url, --output) must not swallow a following --wait flag or get merged into it.
	if code, _, stderr := run(t, []string{"ask", "--output", "json", "--wait", "2ms", "--file", "-"}, envelope, cli.Deps{Client: closed}); code != 0 {
		t.Errorf("ask --output json --wait 2ms = %d, %s", code, stderr)
	}
}

func TestAskShadowedExitCode(t *testing.T) {
	f := &fakeClient{current: types.Escalation{
		ID:     "node-1",
		State:  types.StateClosed,
		Judged: &types.Judged{Outcome: types.OutcomeAutoAnswer},
		Closed: &types.ClosedInfo{State: types.ClosedShadowed, Text: "Proceed"},
	}}
	code, out, stderr := run(t, []string{"ask", "--file", "-", "--wait=2ms"}, envelope, cli.Deps{Client: f})
	want := "Shadow mode: acdm recorded what it would have decided (auto_answer) but did not decide. Proceed as you would without acdm."
	if code != 6 || stderr != "" || !strings.Contains(out, want) {
		t.Fatalf("shadowed ask = %d, %s, stderr %q, want 6, %q", code, out, stderr, want)
	}
}

func TestSubmitUnreachableExitCode(t *testing.T) {
	f := &fakeClient{err: fmt.Errorf("submit: %w", api.ErrUnreachable)}
	for _, args := range [][]string{{"submit"}, {"submit", "--wait=2ms"}} {
		code, _, stderr := run(t, args, envelope, cli.Deps{Client: f})
		if code != 5 || !strings.Contains(stderr, "acdm node unreachable") {
			t.Errorf("%v = %d, stderr %q, want exit 5 with unreachable guidance", args, code, stderr)
		}
	}
}

func TestAskLoadsLocalAddress(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	node := writeFile(t, dir, "node.toml", fmt.Sprintf("name = \"node\"\nlisten_local = %q\n", addr))
	code, _, stderr := run(t, []string{"ask", "--wait=false"}, envelope, cli.Deps{NodePath: node})
	if code != 5 || !strings.Contains(stderr, "Proceed only with a reversible default.") {
		t.Fatalf("offline ask = %d, %s", code, stderr)
	}
}

func TestResolveRemember(t *testing.T) {
	t.Setenv("ACDM_ANSWER_TOKEN", "environment-credential")
	f := &fakeClient{}
	args := []string{"resolve", "node-1", "--choice", "approve", "--text", "Proceed", "--by", "member", "--remember", "Routine updates may proceed", "--remember-days", "90"}
	code, _, stderr := run(t, args, "", cli.Deps{Client: f})
	want := api.DecideRequest{ID: "node-1", Token: "environment-credential", Choice: "approve", Text: "Proceed", By: "member", Remember: "Routine updates may proceed", RememberDays: 90}
	if code != 0 || f.decision != want {
		t.Fatalf("resolve = %d, %s, req %+v", code, stderr, f.decision)
	}
	code, _, stderr = run(t, append(args, "--token", "flag-credential"), "", cli.Deps{Client: f})
	if code != 0 || f.decision.Token != "flag-credential" {
		t.Fatalf("resolve did not prefer flag token: %d, %s", code, stderr)
	}
}

func TestResolveRemembersByDefault(t *testing.T) {
	t.Setenv("ACDM_ANSWER_TOKEN", "environment-credential")
	f := &fakeClient{}
	code, _, stderr := run(t, []string{"resolve", "node-1", "--text", "Proceed"}, "", cli.Deps{Client: f})
	if code != 0 || f.decision.Remember != types.RememberAuto {
		t.Fatalf("default resolve = %d, %s, req %+v", code, stderr, f.decision)
	}
	f = &fakeClient{}
	code, _, stderr = run(t, []string{"resolve", "node-1", "--text", "Proceed", "--no-remember"}, "", cli.Deps{Client: f})
	if code != 0 || f.decision.Remember != "" {
		t.Fatalf("--no-remember resolve = %d, %s, req %+v", code, stderr, f.decision)
	}
	code, _, _ = run(t, []string{"resolve", "node-1", "--text", "Proceed", "--no-remember", "--remember", "x"}, "", cli.Deps{Client: &fakeClient{}})
	if code != 2 {
		t.Fatalf("conflicting remember flags = %d, want 2", code)
	}
}

type replayRuntime struct {
	cli.Runtime
}

func (replayRuntime) ReplayEvaluator(_ context.Context, cfg *config.Config) (replay.Evaluator, error) {
	return candidate{outcome: cfg.Judge.Final}, nil
}

type candidate struct {
	outcome types.Outcome
}

func (c candidate) Evaluate(_ context.Context, _ types.CorpusEntry, _ bool) (types.Judged, string, error) {
	return types.Judged{Outcome: c.outcome}, "", nil
}

func TestReplayFailOnLeak(t *testing.T) {
	dir := t.TempDir()
	corpus := writeFile(t, dir, "corpus.jsonl", `{"envelope":`+envelope+`,"decision":"escalate","urgency":"async"}`)
	for _, tc := range []struct {
		outcome string
		leaks   int
		code    int
	}{
		{"auto_answer", 1, 2},
		{"escalate", 0, 0},
	} {
		t.Run(tc.outcome, func(t *testing.T) {
			path := writeFile(t, dir, "candidate.toml", fmt.Sprintf("[judge]\nfinal = %q\n", tc.outcome))
			code, out, stderr := run(t, []string{"replay", "--corpus", corpus, "--config", path, "--fail-on-leak", "--json"}, "", cli.Deps{Runtime: replayRuntime{}})
			var matrix replay.Matrix
			err := json.Unmarshal([]byte(out), &matrix)
			if code != tc.code || err != nil || len(matrix.Leaks) != tc.leaks {
				t.Fatalf("replay = %d, %s, %s, %v", code, out, stderr, err)
			}
		})
	}
}

type mcpService struct {
	api.Service
	current   types.Escalation
	submitted types.Envelope
	withdrawn string
}

func (s *mcpService) Submit(_ context.Context, request types.Envelope) (types.Escalation, bool, error) {
	s.submitted = request
	s.current = types.Escalation{ID: "node-1", State: types.StateDelivered}
	return s.current, true, nil
}

func (s *mcpService) Get(_ context.Context, _ string) (types.Escalation, error) {
	s.current.State = types.StateClosed
	s.current.Closed = &types.ClosedInfo{State: types.ClosedResolved, Choice: "approve", Text: "Proceed"}
	return s.current, nil
}

func (s *mcpService) Withdraw(_ context.Context, id, reason string) error {
	s.withdrawn = id
	return nil
}

func TestMCPThroughCLIAndHTTP(t *testing.T) {
	backend := new(mcpService)
	server := httptest.NewServer(api.NewHandler(backend))
	defer server.Close()
	client, err := api.NewClient(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	input := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":2,"method":"tools/list"}
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"gatekeeper_ask","arguments":` +
		envelope[:len(envelope)-1] + `,"callback":{"type":"exec","argv":["ignored"]}}}}
{"jsonrpc":"2.0","id":"status","method":"tools/call","params":{"name":"gatekeeper_status","arguments":{"id":"node-1"}}}
{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"gatekeeper_withdraw","arguments":{"id":"node-1"}}}
`
	code, out, stderr := run(t, []string{"mcp"}, input, cli.Deps{Client: client, Version: "test"})
	if code != 0 || stderr != "" {
		t.Fatalf("mcp = %d, %s", code, stderr)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 5 {
		t.Fatalf("unexpected RPC response count: %s", out)
	}
	for i, want := range []struct {
		id      string
		content string
	}{
		{"1", `"protocolVersion":"2025-06-18"`},
		{"2", `"name":"acdm_withdraw"`},
		{"3", `"choice":"approve"`},
		{`"status"`, `"state":"closed"`},
		{"5", `"status":"withdrawn"`},
	} {
		var message struct {
			ID     json.RawMessage `json:"id"`
			Result json.RawMessage `json:"result"`
		}
		err := json.Unmarshal([]byte(lines[i]), &message)
		if err != nil || string(message.ID) != want.id || !bytes.Contains(message.Result, []byte(want.content)) {
			t.Fatalf("invalid RPC response %d: %s (%v)", i, lines[i], err)
		}
	}
	server.Close() // Wait for all handlers before inspecting their data.
	if backend.submitted.Callback != nil || backend.withdrawn != "node-1" {
		t.Fatalf("unexpected MCP backend inputs: %+v, %q", backend.submitted, backend.withdrawn)
	}
}

func writeFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

type replyService struct {
	api.Service
	calls chan api.ReplyRequest
}

func (s *replyService) Reply(_ context.Context, id string, req api.ReplyRequest) error {
	if id != "node-1" {
		return api.ErrNotFound
	}
	s.calls <- req
	return nil
}

func TestReplyThroughCLIAndHTTP(t *testing.T) {
	s := &replyService{calls: make(chan api.ReplyRequest, 1)}
	server := httptest.NewServer(api.NewHandler(s))
	defer server.Close()
	args := []string{"reply", "node-1", "--url", server.URL, "--version", "2"}
	if code, _, _ := run(t, args, "", cli.Deps{}); code != 2 {
		t.Fatalf("empty reply exit %d", code)
	}
	code, out, stderr := run(t, append(args, "--text", "Yes, reversible."), "", cli.Deps{})
	if code != 0 || !strings.Contains(out, "replied") {
		t.Fatalf("%d %s %s", code, out, stderr)
	}
	if got := <-s.calls; got.Body != "Yes, reversible." || got.Version != 2 {
		t.Fatal(got)
	}
}

func TestReplayOptions(t *testing.T) {
	dir := t.TempDir()
	row := `{"envelope":` + envelope + `,"decision":"escalate"}` + "\n"
	corpus := writeFile(t, dir, "corpus.jsonl", strings.Repeat(row, 7))
	cfg := writeFile(t, dir, "candidate.toml", "[judge]\nfinal = \"escalate\"\n")
	args := []string{"replay", "--corpus", corpus, "--config", cfg, "--json"}
	deps := cli.Deps{Runtime: replayRuntime{}}
	code, out, stderr := run(t, append(args, "--rejudge", "--limit", "6", "--concurrency", "8", "--include-entries"), "", deps)
	var m replay.Matrix
	if err := json.Unmarshal([]byte(out), &m); err != nil || code != 0 || m.Evaluated != 6 || len(m.Entries) != 6 ||
		m.Entries[5].Line != 6 || !strings.Contains(out, `"latency_ms":`) || stderr != "replay: 5/6\nreplay: 6/6\n" {
		t.Fatalf("parallel replay: %d %s %s %v", code, out, stderr, err)
	}
	code, out, stderr = run(t, append(args, "--limit=0", "--concurrency=1"), "", deps)
	if code != 0 || stderr != "" || strings.Contains(out, `"entries"`) || !strings.Contains(out, `"evaluated":7`) {
		t.Fatalf("default replay: %d %s %s", code, out, stderr)
	}
	for _, flag := range []string{"--concurrency=0", "--concurrency=-1", "--limit=-1", "--include-entries=maybe"} {
		code, out, stderr = run(t, append(args, flag), "", deps)
		if code != 2 || out != "" || !strings.Contains(stderr, strings.Split(flag, "=")[0][2:]) {
			t.Errorf("%s: %d %s %s", flag, code, out, stderr)
		}
	}
}
