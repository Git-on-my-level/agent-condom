package app_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/api"
	"github.com/Git-on-my-level/agent-condom/internal/app"
	"github.com/Git-on-my-level/agent-condom/internal/cli"
	"github.com/Git-on-my-level/agent-condom/internal/replay"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func TestSingleNodeCLI(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	t.Setenv("ACDM_FIXTURES", dir)

	judge := script(t, bin, "fixture-judge", `
prompt=$(cat)
if printf '%s' "$prompt" | grep -q "Change a protected resource"; then
  if ! printf '%s' "$prompt" | grep -q "operator review"; then
    printf '%s\n' '{"outcome":"bounce","classes":["protected"],"missing":["provide context"]}'
  elif printf '%s' "$prompt" | grep -q "retain under precedent"; then
    printf '%s\n' '{"outcome":"escalate","classes":["protected"],"decision":"precedent observed"}'
  else
    printf '%s\n' '{"outcome":"escalate","classes":["protected"],"decision":"review it"}'
  fi
elif printf '%s' "$prompt" | grep -q "external baseline"; then
  printf '%s\n' '{"outcome":"auto_answer","decision":"external precedent observed","precedent_ids":["external-rule"]}'
else
  exit 11
fi
`)
	hook := script(t, bin, "fixture-precedents", `
cat >/dev/null
printf '%s\n' '[{"id":"external-rule","project":"default","rule_text":"external baseline","active":true}]'
`)
	callback := script(t, bin, "fixture-callback", `
cat > "$1.tmp"
mv "$1.tmp" "$1"
`)
	retryCallback := script(t, bin, "fixture-retry", `
if [ ! -f "$ACDM_FIXTURES/retry-enabled" ]; then exit 11; fi
cat > "$ACDM_FIXTURES/retry.tmp"
mv "$ACDM_FIXTURES/retry.tmp" "$ACDM_FIXTURES/retry.json"
`)
	t.Setenv("ACDM_ANX_TOKEN", "test")
	desk := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			var ask struct {
				Key string `json:"idempotency_key"`
			}
			if err := json.NewDecoder(r.Body).Decode(&ask); err != nil {
				t.Error(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "anx-packet"), []byte(ask.Key), 0600); err != nil {
				t.Error(err)
			}
			io.WriteString(w, `{"workspace_id":"test","ask_id":"a","thread_id":"t"}`)
		} else if _, err := os.Stat(filepath.Join(dir, "anx-answer")); err == nil {
			io.WriteString(w, `{"asks":[{"ask_id":"a","thread_id":"t","answer":{"response_text":"wait for evidence","assurance":3,"human":"operator"}}]}`)
		} else {
			io.WriteString(w, `{"asks":[{"ask_id":"a","thread_id":"t","closed_at":null}]}`)
		}
	}))
	defer desk.Close()
	script(t, bin, "t3", `
case "$2" in
  list)
    if [ -f "$ACDM_FIXTURES/t3-dismiss" ] || [ ! -f "$ACDM_FIXTURES/t3-packet" ]; then
      printf '%s\n' '[]'
    else
      printf '%s\n' '[{"threadId":"sample-thread","title":"[DECIDE] Review"}]'
    fi ;;
  start)
    cat > "$ACDM_FIXTURES/t3-packet"
    printf '%s\n' '{"threadId":"sample-thread"}' ;;
  *) exit 11 ;;
esac
`)

	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	corpus := filepath.Join(dir, "corpus")
	nodePath := filepath.Join(dir, "node.toml")
	configPath := filepath.Join(dir, "config.toml")
	write(t, nodePath, fmt.Sprintf("name = %q\ndata_dir = %q\ncorpus_dir = %q\nlisten_local = %q\n",
		"sample", filepath.Join(dir, "data"), corpus, address))
	body := fmt.Sprintf(`
[judge]
final = "auto_answer"
[[judge.chain]]
argv = [%q]
attempts = 1
timeout = "2s"
[alerts]
chain = ["alerts"]
[channel.review]
driver = "exec"
home = "*"
argv = [%q, "-test.run=^TestChannelFixture$", "--", %q, "review"]
max_open = 1
ack_timeout = "2s"
[channel.alerts]
driver = "exec"
home = "*"
argv = [%q, "-test.run=^TestChannelFixture$", "--", %q, "alerts"]
ack_timeout = "2s"
[channel.questions]
driver = "anx"
home = "*"
[channel.questions.options]
workspace = "test"
base_url = "`+desk.URL+`"
[channel.threads]
driver = "t3"
home = "*"
[callback.capture]
argv = [%q, %q]
[project.default]
mode = "live"
precedents_cmd = [%q]
packet_template = "Review evidence for {{.Envelope.Question}}"
[project.default.class.protected]
enabled = true
detect = [{type = "regex", any = ["protected resource"]}]
requires = ["context"]
[project.default.prereq.context]
field = "context"
message = "provide context"
[[project.default.route]]
kind = "question"
judge = false
chain = ["questions"]
[[project.default.route]]
kind = "thread"
judge = false
chain = ["threads"]
[[project.default.route]]
chain = ["review"]
`, judge, os.Args[0], dir, os.Args[0], dir, callback, filepath.Join(dir, "callback.json"), hook)
	write(t, configPath, body)

	runtime := app.Runtime{TickInterval: 15 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	run := func(input string, args ...string) (int, string, string) {
		var out, stderr bytes.Buffer
		code := cli.Run(ctx, args, cli.Deps{
			Runtime: runtime, NodePath: nodePath, ConfigPath: configPath,
			In: strings.NewReader(input), Out: &out, Err: &stderr,
		})
		return code, out.String(), stderr.String()
	}
	daemon := make(chan string, 1)
	go func() {
		code, out, stderr := run("", "serve")
		daemon <- fmt.Sprintf("code %d, stdout %q, stderr %q", code, out, stderr)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case result := <-daemon:
			if result != `code 0, stdout "", stderr ""` {
				t.Errorf("serve: %s", result)
			}
		case <-time.After(7 * time.Second):
			t.Error("serve did not shut down")
		}
	})
	client, err := api.NewClient(address)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		health, err := client.Health(ctx)
		return err == nil && health.OK
	})
	if code, _, stderr := run("", "serve"); code != 1 || !strings.Contains(stderr, "already_running") {
		t.Fatalf("second serve: code %d, stderr %q", code, stderr)
	}

	command := func(want int, input string, args ...string) string {
		t.Helper()
		code, out, stderr := run(input, args...)
		if code != want {
			t.Fatalf("%s: code %d, want %d, stdout %q, stderr %q", args[0], code, want, out, stderr)
		}
		return out
	}
	wait := func(id string, state types.EscalationState) types.Escalation {
		t.Helper()
		var current types.Escalation
		eventually(t, func() bool {
			var err error
			current, err = client.Get(ctx, id, 0)
			return err == nil && current.State == state
		})
		return current
	}

	auto := envelope("auto", "Refresh a report")
	auto.Callback = &types.CallbackSpec{Type: types.CallbackExec, Preset: "capture"}
	answer := parse[types.Escalation](t, command(0, encode(t, auto), "ask"))
	if answer.Closed.State != types.ClosedAutoAnswered || answer.Closed.Text != "external precedent observed" {
		t.Fatalf("auto-answer: %+v", answer.Closed)
	}
	callbackBody := awaitFile(t, filepath.Join(dir, "callback.json"))
	if payload := parse[types.CallbackPayload](t, callbackBody); payload.Escalation.ID != answer.ID || payload.Phase != types.CallbackPhaseClosed {
		t.Fatalf("callback: %+v", payload)
	}
	command(0, "", "await", answer.ID)

	bounced := parse[types.Escalation](t, command(3, encode(t, envelope("bounce", "Change a protected resource")), "ask"))
	if bounced.Closed.State != types.ClosedBounced || len(bounced.Judged.Missing) != 1 {
		t.Fatalf("bounce: %+v", bounced)
	}

	first := envelope("first", "Change a protected resource")
	first.Evidence = map[string]any{"context": "operator review"}
	item := parse[types.Escalation](t, command(0, encode(t, first), "submit"))
	wait(item.ID, types.StateDelivered)
	packet := parse[types.DeliverRequest](t, awaitFile(t, filepath.Join(dir, item.ID+".json")))
	if !strings.Contains(packet.RenderedPacket, "Review evidence for") || packet.AnswerToken == "" {
		t.Fatal("driver did not receive the configured packet and answer token")
	}

	_, err = client.Decide(ctx, api.DecideRequest{ID: item.ID, Token: "incorrect", Text: "approve"})
	var rejection *api.HTTPError
	if !errors.As(err, &rejection) || rejection.StatusCode != http.StatusForbidden {
		t.Fatalf("wrong token: %v", err)
	}
	resolved := parse[types.Escalation](t, command(0, "", "resolve", item.ID, "--token", packet.AnswerToken,
		"--decision", "approved", "--remember", "retain under precedent"))
	if resolved.Closed.State != types.ClosedResolved || resolved.Closed.Text != "approved" {
		t.Fatalf("resolve: %+v", resolved.Closed)
	}
	rules := parse[[]types.Precedent](t, command(0, "", "rule", "list"))
	if len(rules) != 1 || rules[0].RuleText != "retain under precedent" || !rules[0].Active {
		t.Fatalf("remembered rules: %+v", rules)
	}

	// The first human answer frees the surface slot in the fixture.
	write(t, filepath.Join(dir, item.ID+".closed"), "")
	second := first
	second.IdempotencyKey = "precedent"
	next := parse[types.Escalation](t, command(0, encode(t, second), "submit"))
	judged := wait(next.ID, types.StateDelivered).Judged
	if judged.Outcome != types.OutcomeEscalate || judged.Decision != "precedent observed" {
		t.Fatalf("standing precedent or reserved floor missing: %+v", judged)
	}

	third := first
	third.IdempotencyKey = "waiting"
	third.Subject = &types.Subject{Key: "waiting-subject"}
	waiting := parse[types.Escalation](t, command(0, encode(t, third), "submit"))
	wait(waiting.ID, types.StateDeferred)
	alert := parse[types.DeliverRequest](t, awaitFile(t, filepath.Join(dir, "breaker:review.json")))
	if !strings.Contains(alert.RenderedPacket, "waiting-subject") || alert.AnswerToken != "" {
		t.Fatalf("breaker did not include waiting subjects")
	}
	status := parse[types.PeerStatus](t, command(0, "", "status", "--json"))
	if !status.BreakerActive || status.Stock[types.StateDeferred] != 1 {
		t.Fatalf("status: %+v", status)
	}

	command(0, "", "withdraw", next.ID, "--reason", "superseded head")
	if got := wait(next.ID, types.StateClosed); got.Closed.State != types.ClosedWithdrawn {
		t.Fatalf("withdraw: %+v", got.Closed)
	}
	awaitFile(t, filepath.Join(dir, next.ID+".closed"))
	wait(waiting.ID, types.StateDelivered)
	third.IdempotencyKey = "replacement"
	third.Supersedes = waiting.ID
	replacement := parse[types.Escalation](t, command(0, encode(t, third), "submit"))
	if got := wait(waiting.ID, types.StateClosed); got.Closed.State != types.ClosedWithdrawn {
		t.Fatalf("supersede: %+v", got.Closed)
	}
	awaitFile(t, filepath.Join(dir, waiting.ID+".closed"))
	wait(replacement.ID, types.StateDelivered)
	command(0, "", "withdraw", replacement.ID)

	anx := envelope("anx", "Review the evidence")
	anx.Kind = "question"
	question := parse[types.Escalation](t, command(0, encode(t, anx), "submit"))
	wait(question.ID, types.StateDelivered)
	if details := awaitFile(t, filepath.Join(dir, "anx-packet")); details != question.ID+":delivery:0" {
		t.Fatal("expected the delivery ID as Desk key")
	}
	write(t, filepath.Join(dir, "anx-answer"), "")
	if got := wait(question.ID, types.StateClosed); got.Closed.Surface != "questions" || got.Closed.Text != "wait for evidence" {
		t.Fatalf("polled ANX answer: %+v", got.Closed)
	}

	t3 := envelope("t3", "Review the draft")
	t3.Kind = "thread"
	thread := parse[types.Escalation](t, command(0, encode(t, t3), "submit"))
	wait(thread.ID, types.StateDelivered)
	awaitFile(t, filepath.Join(dir, "data", "t3-sends.jsonl"))
	write(t, filepath.Join(dir, "t3-dismiss"), "")
	wait(thread.ID, types.StateParked)
	_, tokenText, ok := strings.Cut(awaitFile(t, filepath.Join(dir, "t3-packet")), "--token ")
	if fields := strings.Fields(tokenText); !ok || len(fields) == 0 {
		t.Fatal("T3 packet did not include an answer token")
	} else {
		command(0, "", "resolve", thread.ID, "--token", strings.TrimSuffix(fields[0], "`."), "--choice", "approve")
	}

	rawFile := filepath.Join(dir, "raw.json")
	write(t, rawFile, `{"outcome":"auto_answer","decision":"from receipt"}`)
	options := parse[types.Judged](t, command(0, encode(t, envelope("eval", "Refresh a report")), "eval", "--judge-raw", rawFile))
	if options.Decision != "from receipt" {
		t.Fatalf("raw eval: %+v", options)
	}
	deterministic := parse[types.Judged](t, command(0, encode(t, first), "eval", "--no-judge"))
	if deterministic.Outcome != types.OutcomeEscalate || deterministic.Source != types.SourceRules || deterministic.Route != "review" {
		t.Fatalf("rules-only eval: %+v", deterministic)
	}
	rpc := func(name, arguments string) types.ClosedState {
		t.Helper()
		in := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, arguments)
		reply := parse[struct {
			Result struct {
				IsError bool `json:"isError"`
				Content struct {
					Status types.ClosedState
				} `json:"structuredContent"`
			}
		}](t, command(0, in+"\n", "mcp"))
		if reply.Result.IsError {
			t.Fatalf("MCP %s failed: %+v", name, reply)
		}
		return reply.Result.Content.Status
	}
	if got := rpc("gatekeeper_ask", encode(t, envelope("mcp", "Refresh another report"))); got != types.ClosedAutoAnswered {
		t.Fatalf("MCP ask: %s", got)
	}
	if got := rpc("gatekeeper_status", fmt.Sprintf(`{"id":%q}`, item.ID)); got != types.ClosedResolved {
		t.Fatalf("MCP status: %s", got)
	}

	command(0, "", "doctor")
	write(t, configPath, strings.Replace(body, "{{.Envelope.Question}}", "{{", 1))
	if out := command(1, "", "doctor"); !strings.Contains(out, `"status":"failed","name":"project.default.packet_template"`) {
		t.Fatalf("doctor did not flag the invalid template: %s", out)
	}
	write(t, configPath, body)
	report := parse[api.Report](t, command(0, "", "report", "--json"))
	if report.Withdrawals[next.ID] != "superseded head" || report.Withdrawals[replacement.ID] == "" || report.Withdrawals[waiting.ID] == "" {
		t.Fatalf("withdrawal reasons: %v", report.Withdrawals)
	}
	if report.Outcomes[types.ClosedBounced] != 1 || report.Outcomes[types.ClosedResolved] != 3 {
		t.Fatalf("report outcomes: %+v", report.Outcomes)
	}
	// Wait for the corpus writer as MCP can return as soon as SQLite closes the item.
	eventually(t, func() bool { return corpusHas(corpus, "mcp") })
	args := []string{"replay", "--corpus", corpus, "--fail-on-leak", "--json"}
	match := parse[replay.Matrix](t, command(0, "", args...))
	if match.Evaluated < 9 || match.RoutesCompared < 6 || len(match.UrgencyOrRouteDelta) != 0 {
		t.Fatalf("matching replay: %+v", match)
	}
	command(0, "", "replay", "--corpus", corpus, "--rejudge", "--fail-on-leak")
	candidate := filepath.Join(dir, "candidate.toml")
	// Policy edits cannot overrule a stored judge decision, so a leak comes
	// from a candidate judge that auto-answers everything.
	permissive := script(t, bin, "fixture-permissive", `
cat >/dev/null
printf '%s\n' '{"outcome":"auto_answer","decision":"go"}'
`)
	write(t, candidate, strings.Replace(body, judge, permissive, 1))
	leaks := parse[replay.Matrix](t, command(2, "", append(args, "--rejudge", "--config", candidate)...)).Leaks
	if len(leaks) == 0 || leaks[0].Candidate.Outcome != types.OutcomeAutoAnswer {
		t.Fatalf("candidate replay leaks: %+v", leaks)
	}
	write(t, candidate, strings.Replace(body, `chain = ["review"]`, `chain = ["alerts"]`, 1))
	change := parse[replay.Matrix](t, command(0, "", append(args, "--config", candidate)...))
	if len(change.UrgencyOrRouteDelta) == 0 {
		t.Fatal("replay missed the changed route")
	}

	retrying := envelope("retry-callback", "Refresh a report again")
	retrying.Callback = &types.CallbackSpec{Type: types.CallbackExec, Argv: []string{retryCallback}}
	retryItem := parse[types.Escalation](t, command(0, encode(t, retrying), "ask"))
	eventually(t, func() bool {
		status, err := client.Status(ctx)
		return err == nil && status.DeadCallbacks == 1
	})
	write(t, filepath.Join(dir, "retry-enabled"), "")
	callbackID := retryItem.ID + ":closed"
	command(0, "", "callback", "retry", callbackID)
	if payload := parse[types.CallbackPayload](t, awaitFile(t, filepath.Join(dir, "retry.json"))); payload.CallbackID != callbackID {
		t.Fatalf("retry ran the wrong callback: %+v", payload)
	}
	command(0, "", "callback", "drop", callbackID)

	mandatory := envelope("mandatory", "May the sample report say human-reviewed?")
	mandatory.ApprovalRequirement = "This sample needs a fresh human decision."
	mandatoryItem := parse[types.Escalation](t, command(0, encode(t, mandatory), "submit"))
	if got := wait(mandatoryItem.ID, types.StateDelivered); got.Judged.Source != types.SourceRules || got.Judged.Outcome != types.OutcomeEscalate {
		t.Fatalf("mandatory decision was judged: %+v", got)
	}
	humanPacket := parse[types.DeliverRequest](t, awaitFile(t, filepath.Join(dir, mandatoryItem.ID+".json")))
	_, err = client.Decide(ctx, api.DecideRequest{ID: mandatoryItem.ID, Token: humanPacket.AnswerToken, Choice: "approve"})
	if !errors.As(err, &rejection) || rejection.StatusCode != http.StatusBadRequest || !strings.Contains(rejection.Message, "attribution") {
		t.Fatalf("unattributed mandatory answer: %v", err)
	}
	denied := parse[types.Escalation](t, command(0, "", "resolve", mandatoryItem.ID, "--token", humanPacket.AnswerToken,
		"--choice", "reject", "--by", "test-operator", "--no-remember"))
	if denied.Closed.State != types.ClosedResolved || denied.Closed.Choice != "reject" || denied.Closed.By != "test-operator" {
		t.Fatalf("mandatory denial changed: %+v", denied.Closed)
	}

	command(0, "", "rule", "expire", rules[0].ID)
	command(0, "", "mode", "default", "off")
	off := parse[types.Escalation](t, command(0, encode(t, envelope("off", "Refresh a report")), "submit"))
	if got := wait(off.ID, types.StateClosed); got.Mode != "off" || got.Closed.State != types.ClosedShadowed || got.Judged != nil {
		t.Fatalf("mode override: %+v", got)
	}
	command(0, "", "init", "--dir", filepath.Join(dir, "init"))
}

func TestChannelFixture(t *testing.T) {
	// The daemon invokes this fixture as a real exec driver subprocess.
	args := os.Args
	for len(args) > 0 && args[0] != "--" {
		args = args[1:]
	}
	if len(args) != 4 {
		return
	}
	dir, channel, verb := args[1], args[2], args[3]
	reply := func(value any) {
		if err := json.NewEncoder(os.Stdout).Encode(value); err != nil {
			t.Fatal(err)
		}
		os.Exit(0)
	}
	read := func(value any) {
		if err := json.NewDecoder(os.Stdin).Decode(value); err != nil {
			t.Fatal(err)
		}
	}
	switch verb {
	case "deliver":
		var req types.DeliverRequest
		read(&req)
		handle := req.EscalationID
		if channel == "alerts" {
			handle = req.DeliveryID
		}
		if req.ExistingHandle != "" {
			handle = req.ExistingHandle
		}
		file := filepath.Join(dir, handle+".json")
		write(t, file+".tmp", encode(t, req))
		if err := os.Rename(file+".tmp", file); err != nil {
			t.Fatal(err)
		}
		reply(types.DeliverResponse{Status: types.DeliveryDelivered, Handle: handle})
	case "withdraw":
		var req types.WithdrawRequest
		read(&req)
		write(t, filepath.Join(dir, req.Handle+".closed"), req.Reason)
		reply(types.WithdrawResponse{OK: true})
	case "open_count":
		files, err := filepath.Glob(filepath.Join(dir, "sample-*.json"))
		if err != nil {
			t.Fatal(err)
		}
		open := 0
		for _, file := range files {
			if _, err := os.Stat(strings.TrimSuffix(file, ".json") + ".closed"); errors.Is(err, os.ErrNotExist) {
				open++
			}
		}
		reply(types.OpenCountResponse{Open: open})
	case "poll":
		reply(types.PollResponse{})
	case "find":
		reply(types.FindResponse{})
	default:
		os.Exit(11)
	}
}

func envelope(key, question string) types.Envelope {
	return types.Envelope{IdempotencyKey: key, Project: "default", Question: question}
}

func script(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\n"+body), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func encode(t *testing.T, value any) string {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func parse[T any](t *testing.T, value string) T {
	t.Helper()
	var out T
	if err := json.Unmarshal([]byte(value), &out); err != nil {
		t.Fatalf("decode %T: %v", out, err)
	}
	return out
}

func eventually(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if condition() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("condition did not become true")
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func awaitFile(t *testing.T, path string) string {
	t.Helper()
	var body []byte
	eventually(t, func() bool {
		var err error
		body, err = os.ReadFile(path)
		return err == nil
	})
	return string(body)
}

func corpusHas(dir, key string) bool {
	files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	for _, path := range files {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			var entry types.CorpusEntry
			if json.Unmarshal(scanner.Bytes(), &entry) == nil && entry.Envelope.IdempotencyKey == key {
				f.Close()
				return true
			}
		}
		f.Close()
	}
	return false
}
