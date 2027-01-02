package api_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Git-on-my-level/agent-condom/internal/api"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const intakeToken = "test-intake-token-0123456789abcdef"

func startIntake(t *testing.T, svc api.Service, maxBody int64) *httptest.Server {
	t.Helper()
	handler, err := api.NewIntakeHandler(svc, api.IntakeOptions{Token: intakeToken, Version: "v-test", MaxBodyBytes: maxBody})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}

func intakeRequest(t *testing.T, method, url, authorization, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil || !json.Valid(data) && res.StatusCode != 404 && res.StatusCode != 405 {
		t.Fatalf("%s %s = %d %q (%v), want JSON", method, url, res.StatusCode, data, err)
	}
	return res.StatusCode, string(data)
}

func TestIntakeRequiresTokenOnEveryRoute(t *testing.T) {
	svc := &service{}
	server := startIntake(t, svc, 0)
	for _, authorization := range []string{"", "Bearer", "Bearer ", "Bearer wrong", intakeToken, "Basic " + intakeToken, "Bearer " + intakeToken + "x"} {
		for _, route := range [][2]string{{"POST", "/v1/ask"}, {"GET", "/v1/ask/node-1"}, {"GET", "/v1/health"}, {"GET", "/other"}} {
			code, body := intakeRequest(t, route[0], server.URL+route[1], authorization, goodEnvelope)
			if code != 401 || !strings.Contains(body, `"error":"unauthorized"`) || strings.Contains(body, intakeToken) {
				t.Errorf("%s %s with %q = %d %s", route[0], route[1], authorization, code, body)
			}
		}
	}
	if svc.current.ID != "" {
		t.Fatal("an unauthenticated ask was stored")
	}
	if code, body := intakeRequest(t, "GET", server.URL+"/v1/health", "Bearer "+intakeToken, ""); code != 200 || body != `{"ok":true,"version":"v-test"}`+"\n" {
		t.Fatalf("health = %d %s", code, body)
	}
	if _, err := api.NewIntakeHandler(svc, api.IntakeOptions{Token: strings.Repeat("a", 32)}); err != nil {
		t.Errorf("rejected exact 32-byte token: %v", err)
	}
	for _, token := range []string{
		"",
		"short-token",
		strings.Repeat("a", 31),
		"two words " + strings.Repeat("a", 32),
		strings.Repeat("a", 16) + "\v" + strings.Repeat("b", 16),
		strings.Repeat("a", 16) + "\f" + strings.Repeat("b", 16),
		strings.Repeat("a", 16) + "\u00a0" + strings.Repeat("b", 16),
	} {
		if _, err := api.NewIntakeHandler(svc, api.IntakeOptions{Token: token}); err == nil {
			t.Errorf("accepted token %q", token)
		}
	}
}

func TestIntakeSubmitsStructuredAsk(t *testing.T) {
	svc := &service{}
	server := startIntake(t, svc, 0)
	auth := "Bearer " + intakeToken
	body := `{"idempotency_key":"req-1","project":"default","question":"Ship?","callback":{"type":"exec","preset":"notify"},
		"attachments":[{"id":"att_1","caption":"After"}],"dashboard_links":[{"slug":"latency","panel_id":"p1"}],
		"visuals":[{"type":"bar","values":[1,2]}],"items":[{"id":"a","label":"One"},{"id":"b","label":"Two","recommended":true}]}`
	code, out := intakeRequest(t, "POST", server.URL+"/v1/ask", auth, body)
	if code != 202 || !strings.Contains(out, `"created":true`) {
		t.Fatalf("submit = %d %s", code, out)
	}
	got := svc.current.Envelope
	if got.Attachments[0].ID != "att_1" || got.DashboardLinks[0].PanelID != "p1" || len(got.Visuals) != 1 || !got.Items[1].Recommended || got.Callback.Preset != "notify" {
		t.Fatalf("stored envelope = %+v", got)
	}
	if code, out = intakeRequest(t, "POST", server.URL+"/v1/ask", auth, body); code != 202 || !strings.Contains(out, `"created":false`) {
		t.Fatalf("retry = %d %s", code, out)
	}
	if code, out = intakeRequest(t, "POST", server.URL+"/v1/ask", auth, goodEnvelope); code != 409 {
		t.Fatalf("conflict = %d %s", code, out)
	}

	svc.mu.Lock()
	svc.current.State = types.StateClosed
	svc.current.Closed = &types.ClosedInfo{State: types.ClosedResolved, Text: "Yes"}
	svc.current.Envelope.Callback = &types.CallbackSpec{Type: "exec", Argv: []string{"/private/hook"}, Env: map[string]string{"KEY": "hunter2"}}
	svc.mu.Unlock()
	code, out = intakeRequest(t, "GET", server.URL+"/v1/ask/node-1", auth, "")
	if code != 200 || !strings.Contains(out, `"text":"Yes"`) || strings.Contains(out, "hunter2") || strings.Contains(out, "/private/hook") {
		t.Fatalf("get = %d %s", code, out)
	}
	if svc.current.Envelope.Callback.Env["KEY"] != "hunter2" {
		t.Fatal("redaction changed the stored record")
	}
	if code, _ = intakeRequest(t, "GET", server.URL+"/v1/ask/unknown", auth, ""); code != 404 {
		t.Fatalf("unknown id = %d", code)
	}
	// Operator routes do not exist here, even with the token.
	for _, route := range [][2]string{{"POST", "/v1/mode/default"}, {"POST", "/v1/decide"}, {"GET", "/v1/rules"}, {"POST", "/v1/escalations"}} {
		if code, _ = intakeRequest(t, route[0], server.URL+route[1], auth, "{}"); code != 404 {
			t.Errorf("%v = %d, want 404", route, code)
		}
	}
}

func TestIntakeRejectsUnsafeAsks(t *testing.T) {
	svc := &service{}
	server := startIntake(t, svc, 1024)
	with := func(field string) string { return strings.TrimSuffix(goodEnvelope, "}") + "," + field + "}" }
	for _, tc := range []struct {
		name, body, want string
		code             int
	}{
		{"argv", with(`"callback":{"type":"exec","argv":["sh"]}`), "callback argv", 400},
		{"env", with(`"callback":{"type":"exec","preset":"p","env":{"PATH":"/tmp"}}`), "callback argv or env", 400},
		{"handle", with(`"preferred_handle":"thread"`), "preferred_handle", 400},
		{"path", with(`"attachments":[{"path":"/etc/image.png"}]`), "cannot attach local files", 400},
		{"unknown field", with(`"bogus":1`), "bogus", 400},
		{"malformed", `{`, "decode envelope", 400},
		{"unknown project", strings.Replace(goodEnvelope, `"default"`, `"other"`, 1), "unknown project", 400},
		{"too large", strings.Repeat(" ", 1024) + goodEnvelope, "too large", 413},
	} {
		code, body := intakeRequest(t, "POST", server.URL+"/v1/ask", "Bearer "+intakeToken, tc.body)
		if code != tc.code || !strings.Contains(body, tc.want) {
			t.Errorf("%s = %d %s, want %d %q", tc.name, code, body, tc.code, tc.want)
		}
	}
	if svc.current.ID != "" {
		t.Fatal("a rejected ask was stored")
	}
}

func TestIntakeClient(t *testing.T) {
	svc := &service{}
	server := startIntake(t, svc, 0)
	client, err := api.NewIntakeClient(server.URL+"/", intakeToken)
	if err != nil {
		t.Fatal(err)
	}
	env := types.Envelope{IdempotencyKey: "req-1", Project: "default", Question: "Proceed?"}
	for _, want := range []bool{true, false} {
		got, created, err := client.Submit(t.Context(), env)
		if err != nil || got.ID != "node-1" || created != want {
			t.Fatalf("submit = %+v, %t, %v", got, created, err)
		}
	}
	if got, err := client.Get(t.Context(), "node-1", 0); err != nil || got.ID != "node-1" {
		t.Fatal(got, err)
	}
	wrong, _ := api.NewIntakeClient(server.URL, "wrong")
	var status *api.HTTPError
	if _, _, err := wrong.Submit(t.Context(), env); !errors.As(err, &status) || status.StatusCode != 401 {
		t.Fatal(err)
	}
	for url, ok := range map[string]bool{
		"http://10.0.0.5:8787": true, "http://100.64.1.2:8787": true, "http://[fd00::1]:8787": true, "http://node-a:8787": true,
		"https://intake.example.com": true, "http://203.0.113.9:8787": false, "http://user@10.0.0.5:1": false, "ftp://10.0.0.5": false, "10.0.0.5:8787": false,
	} {
		if _, err := api.NewIntakeClient(url, intakeToken); (err == nil) != ok {
			t.Errorf("NewIntakeClient(%q) = %v", url, err)
		}
	}
}
