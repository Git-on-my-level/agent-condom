package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const testWorkerToken = "test-only-worker-token-with-at-least-32-bytes"

type httpClient struct {
	Client
	current types.Escalation
}

func (c *httpClient) Submit(_ context.Context, envelope types.Envelope) (types.Escalation, bool, error) {
	if envelope.Callback != nil || envelope.PreferredHandle != "" {
		panic("worker callback or preferred handle escaped MCP projection")
	}
	c.current = types.Escalation{ID: "single-host-1", State: types.StateClosed, Closed: &types.ClosedInfo{State: types.ClosedAutoAnswered, Text: "Use blue"}}
	return c.current, true, nil
}

func (c *httpClient) Get(context.Context, string, time.Duration) (types.Escalation, error) {
	return c.current, nil
}

func (c *httpClient) Withdraw(context.Context, string) error {
	c.current.State = types.StateClosed
	c.current.Closed = &types.ClosedInfo{State: types.ClosedWithdrawn}
	return nil
}

func TestHTTPWorkerContract(t *testing.T) {
	handler, err := NewHTTPHandler(&httpClient{}, "test-version", testWorkerToken, "https://acdm.example.com")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	post := func(body string, protocol ...string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, server.URL+"/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testWorkerToken)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://acdm.example.com")
		if len(protocol) > 0 {
			req.Header.Set("MCP-Protocol-Version", protocol[0])
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}
	for _, tc := range []struct{ body, want string }{
		{`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`, `"name":"acdm","version":"test-version"`},
		{`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, `"acdm_withdraw"`},
		{`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"acdm_ask","arguments":{"idempotency_key":"req-1","project":"default","question":"Use blue?","preferred_handle":"worker-readable-thread","callback":{"type":"exec","argv":["never-run"]}}}}`, `"status":"auto_answered"`},
		{`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"acdm_status","arguments":{"id":"single-host-1"}}}`, `"text":"Use blue"`},
		{`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"acdm_withdraw","arguments":{"id":"single-host-1"}}}`, `"status":"withdrawn"`},
		{`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"acdm_status","arguments":{"id":"single-host-1"}}}`, `"state":"withdrawn"`},
		{`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"acdm_resolve","arguments":{"id":"single-host-1"}}}`, `"message":"Unknown tool"`},
	} {
		resp := post(tc.body)
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK || !json.Valid(data) || !strings.Contains(string(data), tc.want) {
			t.Fatalf("reply = %s (%d), err %v, want %s", data, resp.StatusCode, err, tc.want)
		}
		if strings.Contains(tc.body, `"method":"tools/call"`) && tc.want != `"message":"Unknown tool"` {
			for _, flag := range []string{`"action_performed":false`, `"human_response":false`} {
				if !strings.Contains(string(data), flag) {
					t.Fatalf("receipt missing %s: %s", flag, data)
				}
			}
		}
		for _, forbidden := range []string{"answer_token", "resolve_command", "acdm_inbox"} {
			if strings.Contains(string(data), forbidden) {
				t.Fatalf("worker reply contains %s: %s", forbidden, data)
			}
		}
	}
	for _, protocol := range []string{"", "2024-11-05", "2025-03-26", "2025-06-18"} {
		t.Run("protocol="+protocol, func(t *testing.T) {
			resp := post(`{"jsonrpc":"2.0","id":8,"method":"ping"}`, protocol)
			data, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != http.StatusOK || !json.Valid(data) || !strings.Contains(string(data), `"result":{}`) {
				t.Fatalf("protocol %q reply = %s (%d), err %v", protocol, data, resp.StatusCode, err)
			}
		})
	}
	resp := post(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusAccepted || len(data) != 0 {
		t.Fatalf("notification = %d, %s", resp.StatusCode, data)
	}
}

func TestHTTPRejectsUnsafeRequests(t *testing.T) {
	handler, err := NewHTTPHandler(nil, "test", testWorkerToken, "https://acdm.example.com")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, method, path, token, origin, contentType, protocol, body string
		status                                                         int
	}{
		{name: "missing credential", status: 401},
		{name: "wrong credential", token: "Bearer wrong", status: 401},
		{name: "cross origin", token: "Bearer " + testWorkerToken, origin: "https://other.example.com", status: 403},
		{name: "no operator API", token: "Bearer " + testWorkerToken, path: "/v1/decide", status: 404},
		{name: "no inbox", token: "Bearer " + testWorkerToken, path: "/inbox", status: 404},
		{name: "no events", token: "Bearer " + testWorkerToken, method: "GET", status: 405},
		{name: "bad media type", token: "Bearer " + testWorkerToken, contentType: "text/plain", status: 415},
		{name: "unsupported protocol", token: "Bearer " + testWorkerToken, protocol: "2099-01-01", body: `{"jsonrpc":"2.0","id":1,"method":"ping"}`, status: 400},
		{name: "bounded body", token: "Bearer " + testWorkerToken, body: strings.Repeat("x", maxMessageBytes+1), status: 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			method, path, media := tc.method, tc.path, tc.contentType
			if method == "" {
				method = "POST"
			}
			if path == "" {
				path = "/mcp"
			}
			if media == "" {
				media = "application/json"
			}
			req := httptest.NewRequest(method, path, strings.NewReader(tc.body))
			req.Header.Set("Authorization", tc.token)
			req.Header.Set("Origin", tc.origin)
			req.Header.Set("Content-Type", media)
			req.Header.Set("MCP-Protocol-Version", tc.protocol)
			resp := httptest.NewRecorder()
			handler.ServeHTTP(resp, req)
			if resp.Code != tc.status {
				t.Fatalf("status = %d, body %s", resp.Code, resp.Body.String())
			}
			if strings.Contains(resp.Body.String(), testWorkerToken) {
				t.Fatal("credential leaked")
			}
		})
	}
}

type blockingHTTPClient struct {
	Client
	entered chan struct{}
	release chan struct{}
}

func (c *blockingHTTPClient) Get(ctx context.Context, id string, _ time.Duration) (types.Escalation, error) {
	c.entered <- struct{}{}
	select {
	case <-c.release:
		return types.Escalation{ID: id, State: types.StateClosed, Closed: &types.ClosedInfo{State: types.ClosedWithdrawn}}, nil
	case <-ctx.Done():
		return types.Escalation{}, ctx.Err()
	}
}

func TestHTTPConcurrentRequestLimit(t *testing.T) {
	client := &blockingHTTPClient{entered: make(chan struct{}, 8), release: make(chan struct{}, 8)}
	handler, err := NewHTTPHandler(client, "test", testWorkerToken, "https://acdm.example.com")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	var workers sync.WaitGroup
	t.Cleanup(func() {
		cancel()
		workers.Wait()
	})
	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body)).WithContext(ctx)
		req.Header.Set("Authorization", "Bearer "+testWorkerToken)
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		return resp
	}
	for round := 0; round < 2; round++ {
		done := make(chan *httptest.ResponseRecorder, 8)
		for i := 0; i < 8; i++ {
			workers.Add(1)
			go func() {
				defer workers.Done()
				done <- post(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"acdm_status","arguments":{"id":"held-request"}}}`)
			}()
		}
		for i := 0; i < 8; i++ {
			select {
			case <-client.entered:
			case <-ctx.Done():
				t.Fatalf("round %d: only %d requests reached the client: %v", round, i, ctx.Err())
			}
		}
		for _, body := range []string{
			`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
			`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
			`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		} {
			resp := post(body)
			if resp.Code != http.StatusTooManyRequests || resp.Header().Get("Retry-After") != "1" {
				t.Fatalf("round %d: excess POST %s = %d, Retry-After %q, body %s", round, body, resp.Code, resp.Header().Get("Retry-After"), resp.Body.String())
			}
		}
		for i := 0; i < 8; i++ {
			client.release <- struct{}{}
		}
		for i := 0; i < 8; i++ {
			select {
			case resp := <-done:
				if resp.Code != http.StatusOK || !json.Valid(resp.Body.Bytes()) || !strings.Contains(resp.Body.String(), `"status":"withdrawn"`) {
					t.Fatalf("round %d: released request = %d, body %s", round, resp.Code, resp.Body.String())
				}
			case <-ctx.Done():
				t.Fatalf("round %d: requests did not finish: %v", round, ctx.Err())
			}
		}
	}
	if resp := post(`{"jsonrpc":"2.0","id":4,"method":"ping"}`); resp.Code != http.StatusOK {
		t.Fatalf("capacity did not recover: status = %d, body %s", resp.Code, resp.Body.String())
	}
}

func TestHTTPRequiresStrongCredentialAndHTTPSOrigin(t *testing.T) {
	for _, tc := range []struct{ token, origin string }{
		{"", "https://acdm.example.com"},
		{"short", "https://acdm.example.com"},
		{testWorkerToken + "\n", "https://acdm.example.com"},
		{testWorkerToken, "http://acdm.example.com"},
		{testWorkerToken, "https://acdm.example.com/mcp"},
		{testWorkerToken, "https://user@acdm.example.com"},
	} {
		if _, err := NewHTTPHandler(nil, "test", tc.token, tc.origin); err == nil {
			t.Fatalf("accepted invalid credential or origin %q", tc.origin)
		}
	}
}

func TestHTTPWorkerReceiptProjection(t *testing.T) {
	for _, tc := range receiptCases() {
		for _, name := range []string{"acdm_ask", "acdm_status"} {
			for _, duplicate := range []bool{false, true} {
				t.Run(tc.name+"/"+name+"/duplicate="+map[bool]string{false: "false", true: "true"}[duplicate], func(t *testing.T) {
					client := &receiptClient{current: types.Escalation{ID: "node-1", State: types.StateClosed, Closed: tc.closed,
						Envelope: types.Envelope{Evidence: map[string]any{"answer_token": "worker-secret"}}}, duplicate: duplicate}
					handler, err := NewHTTPHandler(client, "test", testWorkerToken, "https://acdm.example.com")
					if err != nil {
						t.Fatal(err)
					}
					args := `{"id":"node-1"}`
					if name == "acdm_ask" {
						args = `{"idempotency_key":"req-1","project":"default","question":"Proceed?","approval_requirement":"Release policy requires a fresh human decision.","preferred_handle":"worker-readable-thread","callback":{"type":"exec","argv":["never-run"]}}`
					}
					body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}`
					req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
					req.Header.Set("Authorization", "Bearer "+testWorkerToken)
					req.Header.Set("Content-Type", "application/json")
					resp := httptest.NewRecorder()
					handler.ServeHTTP(resp, req)
					if resp.Code != http.StatusOK {
						t.Fatalf("status = %d, body %s", resp.Code, resp.Body.String())
					}
					assertWorkerReceipt(t, []byte(strings.TrimSpace(resp.Body.String())), tc.closed, tc.human, name == "acdm_ask" && duplicate)
					if name == "acdm_ask" && (client.submitted.ApprovalRequirement != "Release policy requires a fresh human decision." || client.submitted.Callback != nil || client.submitted.PreferredHandle != "") {
						t.Fatalf("incorrect remote envelope: %+v", client.submitted)
					}
				})
			}
		}
	}
}

func TestHTTPWorkerToolSchemaAndAuthority(t *testing.T) {
	handler, err := NewHTTPHandler(nil, "test", testWorkerToken, "https://acdm.example.com")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "acdm_inbox", "acdm_resolve", "acdm_mode", "acdm_policy"} {
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
		if name != "" {
			body = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":{}}}`
		}
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testWorkerToken)
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != http.StatusOK {
			t.Fatalf("status = %d, body %s", resp.Code, resp.Body.String())
		}
		if name != "" {
			if !strings.Contains(resp.Body.String(), `"message":"Unknown tool"`) {
				t.Fatalf("worker control tool %s callable: %s", name, resp.Body.String())
			}
			continue
		}
		var message struct {
			Result struct {
				Tools []tool `json:"tools"`
			} `json:"result"`
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &message); err != nil {
			t.Fatal(err)
		}
		if len(message.Result.Tools) != 3 || message.Result.Tools[0].Name != "acdm_ask" || message.Result.Tools[1].Name != "acdm_status" || message.Result.Tools[2].Name != "acdm_withdraw" {
			t.Fatalf("worker tools = %s", resp.Body.String())
		}
		assertAskSchema(t, message.Result.Tools[0].InputSchema)
	}
}
