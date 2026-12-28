package cli_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/api"
	"github.com/Git-on-my-level/agent-condom/internal/cli"
	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

var commands = []string{
	"init", "serve", "doctor", "ask", "submit", "await", "inbox", "resolve", "withdraw", "rule",
	"eval", "replay", "report", "status", "mode", "callback", "mcp", "service", "version", "update",
}

// A nil Client and Runtime make any command that acts panic or fail.
func TestHelpPrintsToStdout(t *testing.T) {
	root := ""
	for _, args := range [][]string{{}, {"help"}, {"-h"}, {"--help"}, {"help", "--help"}, {"--json", "--help"}} {
		code, out, stderr := run(t, args, "", cli.Deps{})
		if code != 0 || stderr != "" || len(out) > 2048 {
			t.Fatalf("%v = %d, %d bytes, %q", args, code, len(out), stderr)
		}
		root = out
	}
	for _, name := range commands {
		if !strings.Contains(root, "\n  "+name+" ") {
			t.Errorf("root help does not describe %s", name)
		}
	}
	topics := append([]string{
		"update status", "update now", "update policy", "rule add", "rule list", "rule expire", "mcp config", "mcp serve",
		"service install", "service uninstall", "service status",
	}, commands...)
	for _, topic := range topics {
		words := strings.Fields(topic)
		var want string
		for _, args := range [][]string{
			append([]string{"help"}, words...), append(words, "--help"), append(words, "-h"),
			append([]string{"--json"}, append(words, "--help")...),
		} {
			code, out, stderr := run(t, args, "", cli.Deps{})
			if code != 0 || stderr != "" || len(out) > 1536 {
				t.Errorf("%v = %d, %d bytes, stderr %q", args, code, len(out), stderr)
			}
			if want == "" {
				want = out
			}
			if out != want || !strings.HasPrefix(out, "Usage: acdm "+words[0]) || !strings.Contains(out, "\nExample:\n") {
				t.Errorf("%v printed %q", args, out)
			}
		}
	}
	for _, name := range []string{"resolve", "withdraw", "mode", "callback", "rule", "service"} {
		if code, out, _ := run(t, []string{name}, "", cli.Deps{}); code != 0 || !strings.HasPrefix(out, "Usage: ") {
			t.Errorf("bare %s = %d, %q", name, code, out)
		}
	}
	code, out, _ := run(t, []string{"help", "--all", "--json"}, "", cli.Deps{})
	var catalog map[string]string
	if err := json.Unmarshal([]byte(out), &catalog); code != 0 || err != nil || catalog["ask"] == "" {
		t.Errorf("catalog = %d, %v", code, err)
	}
}

type errorLine struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
	WriteSent bool   `json:"write_sent"`
	Next      string `json:"next"`
}

func parseError(t *testing.T, args []string, out, stderr string) errorLine {
	t.Helper()
	var line errorLine
	if err := json.Unmarshal([]byte(stderr), &line); err != nil || out != "" || len(stderr) > 300 || strings.Count(stderr, "\n") != 1 {
		t.Errorf("%v: stdout %q, stderr %q (%d bytes, %v)", args, out, stderr, len(stderr), err)
	}
	return line
}

func TestUsageErrors(t *testing.T) {
	for _, tc := range []struct{ args, message, next string }{
		{"bogus", `unknown command "bogus"`, "acdm help"},
		{"bogus --help", `unknown command "bogus"`, "acdm help"},
		{"help bogus", `unknown command "bogus"`, "acdm help"},
		{"--bogus status", "unknown flag --bogus", "acdm help"},
		{"status --bogus", "unknown flag --bogus", "acdm help status"},
		{"mode default --bogus live", "unknown flag --bogus", "acdm help mode"},
		{"mode default loud", `unknown mode "loud": use off, shadow or live`, "acdm help mode"},
		{"rule bogus", `unknown rule action "bogus": use add, list or expire`, "acdm help rule"},
		{"rule list --bogus", "unknown flag --bogus", "acdm help rule list"},
		{"service bogus", `unknown service action "bogus": use install, uninstall or status`, "acdm help service"},
		{"mcp bogus", "usage: acdm mcp [config | serve]", "acdm help mcp"},
		{"callback bogus ID", `unknown callback action "bogus": use retry or drop`, "acdm help callback"},
		{"await", "usage: acdm await ID [--wait DURATION]", "acdm help await"},
		{"status extra", "usage: acdm status [--fleet]", "acdm help status"},
		{"ask --no-wait --wait 5s", "--no-wait cannot be combined with --wait", "acdm help ask"},
		{"status --fleet --url http://127.0.0.1:1", "--fleet uses the local config and cannot be combined with --url", "acdm help status"},
	} {
		args := strings.Fields(tc.args)
		code, out, stderr := run(t, args, "", cli.Deps{})
		line := parseError(t, args, out, stderr)
		if code != 2 || line.Code != "usage" || line.Message != tc.message || line.Next != tc.next {
			t.Errorf("%s = %d, %+v", tc.args, code, line)
		}
	}
}

// The embedded nil Client panics if any of these reach the node.
func TestMissingFlagValueNeverActs(t *testing.T) {
	for _, tc := range []struct{ args, flag string }{
		{"withdraw node-1 --reason", "reason"},
		{"withdraw node-1 -reason", "reason"},
		{"withdraw --reason -- node-1", "reason"},
		{"resolve node-1 --token tok --text", "text"},
		{"rule add --text", "text"},
		{"mode default live --url", "url"},
		{"ask --file", "file"},
	} {
		args := strings.Fields(tc.args)
		code, out, stderr := run(t, args, envelope, cli.Deps{Client: &fakeClient{}})
		line := parseError(t, args, out, stderr)
		if code != 2 || line.Code != "usage" || line.Message != "flag --"+tc.flag+" needs a value" {
			t.Errorf("%s = %d, %+v", tc.args, code, line)
		}
	}
}

type opsClient struct {
	cli.Client
	err    error
	report api.Report
}

func (f *opsClient) WithdrawWithReason(context.Context, string, string) error { return f.err }
func (f *opsClient) SetMode(context.Context, string, string) error            { return f.err }
func (f *opsClient) RetryCallback(context.Context, string) error              { return f.err }
func (f *opsClient) DropCallback(context.Context, string) error               { return f.err }
func (f *opsClient) ExpireRule(context.Context, string) error                 { return f.err }
func (f *opsClient) ListRules(context.Context) ([]types.Precedent, error) {
	return []types.Precedent{}, f.err
}
func (f *opsClient) Report(context.Context, string) (api.Report, error) { return f.report, f.err }
func (f *opsClient) Status(context.Context) (types.PeerStatus, error) {
	return types.PeerStatus{Node: "node"}, f.err
}

func TestCompactJSONByDefault(t *testing.T) {
	deps := cli.Deps{Client: &opsClient{}, Version: "v1"}
	for _, tc := range []struct{ args, want string }{
		{"mode default live", `{"mode":"live","project":"default","status":"mode_set"}`},
		{"withdraw node-1", `{"id":"node-1","status":"withdrawn"}`},
		{"callback retry node-1:closed", `{"callback_id":"node-1:closed","status":"retry_scheduled"}`},
		{"callback drop node-1:closed", `{"callback_id":"node-1:closed","status":"dropped"}`},
		{"rule expire rule-1", `{"id":"rule-1","status":"expired"}`},
		{"rule list", `[]`},
		{"rule --json list", `[]`},
		{"version", `{"version":"v1"}`},
		{"--version", `{"version":"v1"}`},
		{"--json version", `{"version":"v1"}`},
		{"version --output json", `{"version":"v1"}`},
		{"version --text", "acdm v1"},
		{"--text version", "acdm v1"},
		{"mode --output=text default live", "default is now live"},
	} {
		code, out, stderr := run(t, strings.Fields(tc.args), "", deps)
		if code != 0 || stderr != "" || out != tc.want+"\n" {
			t.Errorf("%s = %d, %q, %q", tc.args, code, out, stderr)
		}
	}
	for _, args := range []string{"status", "status --json", "report", "report --all"} {
		code, out, _ := run(t, strings.Fields(args), "", deps)
		if code != 0 || strings.Count(out, "\n") != 1 || !json.Valid([]byte(out)) {
			t.Errorf("%s = %d, %q", args, code, out)
		}
	}
}

func TestReportBoundsAutoAnswers(t *testing.T) {
	f := &opsClient{report: api.Report{Date: "2026-01-31"}}
	for i := range 25 {
		f.report.AutoAnswers = append(f.report.AutoAnswers, types.Escalation{
			ID: fmt.Sprintf("node-%d", i), CreatedAt: time.Unix(int64(i), 0), Closed: &types.ClosedInfo{Text: "Proceed"},
		})
	}
	_, out, _ := run(t, []string{"report"}, "", cli.Deps{Client: f})
	var summary struct {
		Total int              `json:"auto_answers_total"`
		Items []map[string]any `json:"auto_answers"`
		Next  string           `json:"next"`
	}
	if err := json.Unmarshal([]byte(out), &summary); err != nil {
		t.Fatal(err)
	}
	if summary.Total != 25 || len(summary.Items) != 20 || summary.Items[0]["id"] != "node-24" || summary.Next != "acdm report --date 2026-01-31 --all" {
		t.Fatalf("summary = %s", out)
	}
}

func TestErrorsClassifyWrites(t *testing.T) {
	lost := &url.Error{Op: "Post", URL: "http://127.0.0.1", Err: io.EOF}
	for _, tc := range []struct {
		args string
		err  error
		want errorLine
	}{
		{"status", fmt.Errorf("get: %w", api.ErrUnreachable), errorLine{Code: "unreachable", Retryable: true}},
		{"status", lost, errorLine{Code: "transport", Retryable: true}},
		{"mode default live", fmt.Errorf("post: %w", api.ErrUnreachable), errorLine{Code: "unreachable", Retryable: true}},
		{"mode default live", lost, errorLine{Code: "outcome_unknown", WriteSent: true}},
		{"withdraw node-1", &api.HTTPError{StatusCode: 404, Message: strings.Repeat("é\"", 400)}, errorLine{Code: "not_found"}},
		{"withdraw node-1", &api.HTTPError{StatusCode: 500, Message: "internal server error"}, errorLine{Code: "server_error", WriteSent: true}},
	} {
		args := strings.Fields(tc.args)
		code, out, stderr := run(t, args, "", cli.Deps{Client: &opsClient{err: tc.err}})
		got := parseError(t, args, out, stderr)
		if code != 1 || got.Code != tc.want.Code || got.Retryable != tc.want.Retryable || got.WriteSent != tc.want.WriteSent || got.Next == "" {
			t.Errorf("%s with %.60v = %d, %+v", tc.args, tc.err, code, got)
		}
	}
}

func TestAskTemplate(t *testing.T) {
	code, out, stderr := run(t, []string{"ask", "--template"}, "", cli.Deps{})
	if code != 0 || stderr != "" {
		t.Fatalf("template = %d, %q", code, stderr)
	}
	if _, err := types.DecodeEnvelope(strings.NewReader(out)); err != nil {
		t.Fatalf("template is not a valid envelope: %v", err)
	}
}

func TestNoWaitIsNotApproval(t *testing.T) {
	pending := &fakeClient{current: types.Escalation{ID: "node-1", State: types.StateReceived}}
	for _, args := range [][]string{{"ask", "--no-wait"}, {"submit"}, {"submit", "--wait=0"}} {
		code, out, stderr := run(t, args, envelope, cli.Deps{Client: pending})
		var got struct {
			Status, ID, Next, Deprecated string
			Approved                     *bool
		}
		err := json.Unmarshal([]byte(out), &got)
		if err != nil || code != 0 || stderr != "" || got.Status != "admitted_pending" || got.Approved == nil || *got.Approved ||
			got.ID != "node-1" || got.Next != "acdm await node-1" || (got.Deprecated != "") != (args[0] == "submit") {
			t.Errorf("%v = %d, %s, %q", args, code, out, stderr)
		}
	}
	// A repeated ask that already closed reports its real outcome.
	bounced := &fakeClient{current: types.Escalation{ID: "node-1", State: types.StateClosed, Closed: &types.ClosedInfo{State: types.ClosedBounced}}}
	if code, out, _ := run(t, []string{"ask", "--no-wait"}, envelope, cli.Deps{Client: bounced}); code != 3 || strings.Contains(out, "admitted_pending") {
		t.Errorf("closed ask = %d, %s", code, out)
	}
}

type lostWaitClient struct{ fakeClient }

func (*lostWaitClient) Get(context.Context, string, time.Duration) (types.Escalation, error) {
	return types.Escalation{}, errors.New("connection lost")
}

func TestAskReportsAdmissionWhenWaitFails(t *testing.T) {
	f := &lostWaitClient{fakeClient{current: types.Escalation{ID: "node-1", State: types.StateReceived}}}
	args := []string{"ask", "--wait", "5s"}
	code, out, stderr := run(t, args, envelope, cli.Deps{Client: f})
	if got := parseError(t, args, out, stderr); code != 1 || !got.WriteSent || got.Next != "acdm await node-1" {
		t.Errorf("ask = %d, %+v", code, got)
	}
}

type checkRuntime struct {
	cli.Runtime
	checks []cli.Check
}

func (r checkRuntime) Doctor(context.Context, *config.NodeConfig, *config.Config) ([]cli.Check, error) {
	return r.checks, nil
}

func TestDoctorShowsExceptions(t *testing.T) {
	deps, _ := inboxFixture(t)
	deps.Runtime = checkRuntime{checks: []cli.Check{{Name: "good", OK: true}, {Name: "judge", Warn: true}, {Name: "/healthz", Detail: "down"}}}
	code, out, _ := run(t, []string{"doctor"}, "", deps)
	want := `{"ok":false,"counts":{"failed":1,"ok":2,"warn":1},"checks":[{"status":"warn","name":"judge"},{"status":"failed","name":"/healthz","detail":"down"}]}` + "\n"
	if code != 1 || out != want {
		t.Errorf("doctor = %d, %s", code, out)
	}
	if _, out, _ := run(t, []string{"doctor", "--all"}, "", deps); strings.Count(out, `"status"`) != 4 {
		t.Errorf("doctor --all = %s", out)
	}
	if _, out, _ := run(t, []string{"doctor", "--text"}, "", deps); !strings.Contains(out, "failed  /healthz  down\n") {
		t.Errorf("doctor --text = %s", out)
	}
}

func TestNodeURL(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/v1/status"):
			fmt.Fprint(w, `{"node":"remote"}`)
		case strings.HasSuffix(r.URL.Path, "/v1/decide"), strings.Contains(r.URL.Path, "/v1/escalations"):
			fmt.Fprint(w, `{"id":"remote-1","state":"closed","closed":{"state":"resolved"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	deps := cli.Deps{NodePath: t.TempDir() + "/missing.toml"}
	for _, args := range [][]string{
		{"status"}, {"ask"}, {"await", "remote-1"}, {"withdraw", "remote-1"},
		{"resolve", "remote-1", "--token", "tok", "--text", "ok"},
	} {
		code, out, stderr := run(t, append(args, "--url", server.URL), envelope, deps)
		if code != 0 || !strings.Contains(out, "remote") {
			t.Errorf("%v --url = %d, %s, %s", args, code, out, stderr)
		}
		t.Setenv("ACDM_URL", server.URL+"/")
		if code, _, stderr := run(t, args, envelope, deps); code != 0 {
			t.Errorf("%v with ACDM_URL = %d, %s", args, code, stderr)
		}
		t.Setenv("ACDM_URL", "")
	}
	if code, _, stderr := run(t, []string{"inbox", "--url", server.URL}, "", deps); code != 1 || !strings.Contains(stderr, "files on the node's host") {
		t.Errorf("inbox without config = %d, %s", code, stderr)
	}
	inbox, _ := inboxFixture(t)
	inbox.Client = nil
	if code, out, stderr := run(t, []string{"inbox", "--url", server.URL}, "", inbox); code != 0 || out != "[]\n" || stderr != "" {
		t.Errorf("inbox --url = %d, %s, %s", code, out, stderr)
	}
	for _, bad := range []string{"http://example.com:7465", "http://", "127.0.0.1:7465", "https://", "https://user:secret@example.com", "https://example.com?x=1"} {
		args := []string{"status", "--url", bad}
		code, out, stderr := run(t, args, "", deps)
		parseError(t, args, out, stderr)
		if code != 2 || strings.Contains(stderr, "secret") {
			t.Errorf("--url %s = %d, %s", bad, code, stderr)
		}
	}
}

func TestDoctorFlagsEmptyArgvExecutable(t *testing.T) {
	root := t.TempDir()
	node := writeFile(t, root, "node.toml", "name = \"node\"\n")
	cfg := writeFile(t, root, "config.toml", `
[alerts]
chain = ["inbox"]

[channel.inbox]
driver = "inbox"
home = "*"

[channel.broken]
driver = "exec"
home = "*"
argv = [""]
`)
	code, out, _ := run(t, []string{"doctor"}, "", cli.Deps{NodePath: node, ConfigPath: cfg})
	if code != 1 || !strings.Contains(out, `"name":"channel.broken","detail":"executable is required"`) {
		t.Fatalf("doctor empty argv = %d, %s", code, out)
	}
}

func TestMCPSubcommandLeadingOutputFlagsAndHelp(t *testing.T) {
	code, out, stderr := run(t, []string{"mcp", "--json", "config", "--client", "codex"}, "", cli.Deps{})
	var snippets map[string]string
	if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &snippets) != nil || !strings.Contains(snippets["codex"], "codex mcp add acdm") {
		t.Fatalf("mcp --json config = %d, %q, %q", code, out, stderr)
	}
	for _, topic := range []string{"config", "serve"} {
		code, out, stderr := run(t, []string{"mcp", "help", topic}, "", cli.Deps{})
		if code != 0 || stderr != "" || !strings.HasPrefix(out, "Usage: acdm mcp "+topic) {
			t.Fatalf("mcp help %s = %d, %q, %q", topic, code, out, stderr)
		}
	}
	code, out, stderr = run(t, []string{"mcp", "help", "bogus"}, "", cli.Deps{})
	line := parseError(t, []string{"mcp", "help", "bogus"}, out, stderr)
	if code != 2 || line.Code != "usage" {
		t.Fatalf("mcp help bogus = %d, %+v", code, line)
	}
}

func TestUpdateCommands(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("ACDM_UPDATE_POLICY", "")
	t.Setenv("ACDM_AUTO_UPDATE", "")
	for _, args := range [][]string{{"update", "policy", "invalid"}, {"update", "status", "--check"}, {"update", "now", "--scheduled", "--check"}, {"update", "policy"}} {
		code, out, stderr := run(t, args, "", cli.Deps{})
		if code != 2 || parseError(t, args, out, stderr).Code != "usage" {
			t.Errorf("%v: %d %s", args, code, stderr)
		}
	}
	code, out, stderr := run(t, []string{"update", "policy", "notify", "--text"}, "", cli.Deps{})
	if code != 0 || !strings.Contains(out, "notify") || stderr != "" {
		t.Fatal(code, out, stderr)
	}
	code, out, stderr = run(t, []string{"--json", "update", "status"}, "", cli.Deps{})
	var s map[string]any
	if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &s) != nil || s["managed"] != false || s["policy"] != "notify" || s["failure_reason"] != "" {
		t.Fatal(code, out, stderr)
	}
	code, out, stderr = run(t, []string{"update", "now"}, "", cli.Deps{})
	if code != 1 || out != "" || !strings.Contains(stderr, "unmanaged install") {
		t.Fatal(code, out, stderr)
	}
}
