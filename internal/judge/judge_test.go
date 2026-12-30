package judge_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/judge"
	"github.com/Git-on-my-level/agent-condom/internal/policy"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

var now = time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)

func loadPolicy(t *testing.T, name string) policy.Policy {
	t.Helper()
	p, err := policy.Load(config.ProjectConfig{Extends: name})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestExtractDecision(t *testing.T) {
	wrapper, err := json.Marshal(map[string]any{
		"result": map[string]string{"content": "Thinking...\n```json\n{\"outcome\":\"auto_answer\",\"decision\":\"go\"}\n```"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, input, want string }{
		{"prose", "I'll decide.\n ```json\n{ \"outcome\":\"auto_answer\", \"decision\":\"go\" }\n```", "go"},
		{"wrapper", "noise " + string(wrapper), "go"},
		{"multiple", `{"outcome":"auto_answer","decision":"first"} noise {broken {"outcome":"escalate","decision":"last"} {"outcome":"maybe"}`, "last"},
		{"array and nested source order", `[{"z":{"outcome":"bounce","decision":"first"},"a":{"outcome":"escalate","decision":"last"}}]`, "last"},
		{"decision reasoning is data", `{"outcome":"escalate","classes":["access"],"decision":"outer","reasoning":"example {\"outcome\":\"auto_answer\",\"decision\":\"inner\"}"}`, "outer"},
		{"malformed optional field", `{"outcome":"auto_answer","decision":"go"} {"outcome":"bounce","missing":true,"decision":"last"}`, "last"},
		{"malformed JSON", `{"outcome":"escalate",}`, ""},
		{"invalid outcome", `{"outcome":"maybe"}`, ""},
		{"no JSON", "no json at all", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, raw, err := judge.ExtractDecision(tc.input)
			if tc.want == "" {
				if err == nil || raw != nil {
					t.Fatalf("accepted invalid output %s", raw)
				}
			} else if err != nil || got.Decision != tc.want || !json.Valid(raw) {
				t.Fatalf("decision=%+v raw=%s err=%v", got, raw, err)
			}
		})
	}
}

func TestRetryThenFallbackJudgeAndReplay(t *testing.T) {
	p := loadPolicy(t, "builtin:swe-ops")
	dir := t.TempDir()
	requests := filepath.Join(dir, "requests.jsonl")
	paths := filepath.Join(dir, "paths")
	e := types.Envelope{
		Project: "example", IdempotencyKey: "ISSUE-42", Question: "merge the refactor?",
		PreferredHandle: "opaque-routing-handle",
		Callback:        &types.CallbackSpec{Type: types.CallbackExec, Env: map[string]string{"EXAMPLE_TOKEN": "callback-only-value"}},
	}
	prompt, err := judge.RenderPrompt("", e, policy.Analyze(e, p, now), p, now, nil)
	if err != nil || strings.Contains(prompt, "callback-only-value") || strings.Contains(prompt, e.PreferredHandle) {
		t.Fatalf("default prompt includes routing data or failed to render: %v", err)
	}
	entry := func(body string) config.JudgeRunner {
		script := `
cat "$1" >> "$ACDM_TEST_REQUESTS" || exit 11
printf '\n' >> "$ACDM_TEST_REQUESTS"
printf '%s\n' "$1" >> "$ACDM_TEST_PATHS"
grep -q 'merge the refactor?' || exit 11
` + body
		return config.JudgeRunner{
			Argv:    []string{"/bin/sh", "-c", script, "judge", "{request_file}"},
			Env:     map[string]string{"ACDM_TEST_REQUESTS": requests, "ACDM_TEST_PATHS": paths},
			Timeout: "5s",
		}
	}
	r := judge.ChainRunner{Config: config.JudgeConfig{
		Chain: []config.JudgeRunner{
			entry("exit 10"),
			entry(`printf '%s\n' 'note {"outcome":"escalate", "decision":"Merge it.", "extension":"kept"}'`),
		},
		Final: types.OutcomeBounce,
	}}
	got, err := r.Run(context.Background(), e, p, now, nil, false)
	wantRaw := `{"outcome":"escalate", "decision":"Merge it.", "extension":"kept"}`
	if err != nil || got.Outcome != types.OutcomeEscalate || got.JudgeIndex == nil || *got.JudgeIndex != 1 ||
		got.JudgeOutcome != types.OutcomeEscalate || got.Decision != "Merge it." || string(got.JudgeRaw) != wantRaw {
		t.Fatalf("unexpected decision: %+v, %v", got, err)
	}
	list := strings.Split(strings.TrimSpace(read(t, requests)), "\n")
	if len(list) != 3 {
		t.Fatalf("got %d attempts, want 3", len(list))
	}
	keys := make(map[string]bool)
	for _, line := range list {
		var attempt struct {
			Request    types.Envelope `json:"request"`
			RequestKey string         `json:"request_key"`
		}
		if err := json.Unmarshal([]byte(line), &attempt); err != nil {
			t.Fatal(err)
		}
		if attempt.RequestKey == "" || keys[attempt.RequestKey] || attempt.Request.Question != e.Question {
			t.Fatalf("invalid attempt: %+v", attempt)
		}
		if attempt.Request.Callback != nil || attempt.Request.PreferredHandle != "" {
			t.Fatal("attempt file includes routing data")
		}
		keys[attempt.RequestKey] = true
	}
	for _, path := range strings.Fields(read(t, paths)) {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("attempt file still exists: %s (%v)", path, err)
		}
	}
	replayed, err := judge.EvalDeterministic(e, got.JudgeRaw, p, now, r.Config.Final, false)
	if err != nil || replayed.Outcome != got.Outcome || replayed.Decision != got.Decision ||
		replayed.Urgency != got.Urgency || string(replayed.JudgeRaw) != wantRaw {
		t.Fatalf("unexpected replay: %+v, %v", replayed, err)
	}
}

func TestFinalFallback(t *testing.T) {
	ctx := context.Background()
	p := loadPolicy(t, "builtin:swe-ops")
	r := judge.ChainRunner{Config: config.JudgeConfig{Chain: []config.JudgeRunner{
		{Argv: []string{"/bin/sh", "-c", "exit 10"}},
		{Argv: []string{"/bin/sh", "-c", "printf invalid"}, Attempts: 1},
	}}}
	for _, outcome := range []types.Outcome{types.OutcomeAutoAnswer, types.OutcomeBounce, types.OutcomeEscalate} {
		r.Config.Final = outcome
		got, err := r.Run(ctx, types.Envelope{Question: "merge refactor?"}, p, now, nil, false)
		if err == nil || got.Outcome != outcome || got.JudgeIndex != nil || got.JudgeRaw != nil ||
			got.Source != types.SourceRules || !strings.Contains(got.JudgeError, "judge 0 attempt 2") ||
			!strings.Contains(got.JudgeError, "judge 1 attempt 1") {
			t.Fatalf("fallback %s: %+v, %v", outcome, got, err)
		}
	}
	r.Config.Final = types.OutcomeAutoAnswer
	e := types.Envelope{Question: "I recommend a $900 one-time license purchase."}
	got, err := r.Run(ctx, e, p, now, nil, false)
	if err == nil || got.Outcome != types.OutcomeEscalate || !slices.Equal(got.Classes, []string{"spend"}) {
		t.Fatalf("hinted class fallback: %+v, %v", got, err)
	}
	r.Config.Final = types.OutcomeBounce
	e = types.Envelope{Question: "SEV 0: queue stalls", P0: true}
	got, err = r.Run(ctx, e, p, now, nil, false)
	if err == nil || got.Outcome != types.OutcomeEscalate || got.Urgency != types.UrgencyBlocking {
		t.Fatalf("P0 fallback: %+v, %v", got, err)
	}
}

func TestStandingPrecedents(t *testing.T) {
	p := loadPolicy(t, "builtin:swe-ops")
	expired := now
	e := types.Envelope{Project: "example", Question: "I recommend we email beta testers about the maintenance window."}
	local := []types.Precedent{
		{ID: "local", Project: e.Project, Classes: []string{"customer_comms"}, RuleText: "LOCAL_RULE", Active: true},
		{ID: "expired", Project: e.Project, RuleText: "EXPIRED_RULE", Active: true, ExpiresAt: &expired},
		{ID: "inactive", Project: e.Project, RuleText: "INACTIVE_RULE"},
		{ID: "other", Project: "other", RuleText: "OTHER_RULE", Active: true},
		{ID: "unrelated", Project: e.Project, Classes: []string{"spend"}, RuleText: "UNRELATED_RULE", Active: true},
	}
	path := filepath.Join(t.TempDir(), "prompt")
	r := judge.ChainRunner{
		PrecedentsCmd: []string{"/bin/sh", "-c", `
grep -Fq '"project":"example"' || exit 11
printf '%s' '[{"id":"external","project":"example","classes":["customer_comms"],"rule_text":"EXTERNAL_RULE","active":true}]'
`},
		StaticPrecedents: []config.StaticPrecedent{{ID: "static", RuleText: "STATIC_RULE"}},
		Config: config.JudgeConfig{Chain: []config.JudgeRunner{{
			Argv: []string{"/bin/sh", "-c", `cat > "$ACDM_TEST_PROMPT"
printf '%s' '{"outcome":"auto_answer","precedent_ids":["external","unknown","local","external","static","expired"]}'`},
			Env: map[string]string{"ACDM_TEST_PROMPT": path},
		}}},
	}
	got, err := r.Run(context.Background(), e, p, now, local, false)
	if err != nil || got.JudgeError != "" || got.Outcome != types.OutcomeAutoAnswer ||
		!slices.Equal(got.PrecedentsCited, []string{"external", "local", "static"}) {
		t.Fatalf("precedents result: %+v, %v", got, err)
	}
	prompt := read(t, path)
	for _, value := range []string{"LOCAL_RULE", "EXTERNAL_RULE", "STATIC_RULE", "UNRELATED_RULE", "recurring_per_day", e.Question, "customer_comms"} {
		if !strings.Contains(prompt, value) {
			t.Errorf("prompt missing %q", value)
		}
	}
	for _, value := range []string{"EXPIRED_RULE", "INACTIVE_RULE", "OTHER_RULE"} {
		if strings.Contains(prompt, value) {
			t.Errorf("prompt injected inapplicable %q", value)
		}
	}

	r.PrecedentsCmd = []string{"/bin/sh", "-c", "sleep 10"}
	r.PrecedentsTimeout = 30 * time.Millisecond
	got, err = r.Run(context.Background(), e, p, now, local, false)
	if err != nil || !strings.Contains(got.JudgeError, "deadline exceeded") ||
		!slices.Equal(got.PrecedentsCited, []string{"local", "static"}) {
		t.Fatalf("precedent timeout result: %+v, %v", got, err)
	}
}

func TestTimeoutKillsProcessGroupAndSkipAvoidsExec(t *testing.T) {
	path := filepath.Join(t.TempDir(), "child-output")
	r := judge.ChainRunner{
		Prompt: "test prompt",
		Config: config.JudgeConfig{Chain: []config.JudgeRunner{{
			Argv:    []string{"/bin/sh", "-c", `(sleep 0.4; printf escaped > "$ACDM_TEST_CHILD") & wait`},
			Env:     map[string]string{"ACDM_TEST_CHILD": path},
			Timeout: "100ms", Attempts: 1,
		}}},
	}
	e := types.Envelope{Kind: "human_gate", Question: "ready"}
	got, err := r.Run(context.Background(), e, policy.Policy{}, now, nil, true)
	if err != nil || got.Outcome != types.OutcomeEscalate || got.Urgency != types.UrgencyBlocking || got.JudgeRaw != nil {
		t.Fatalf("skip result: %+v, %v", got, err)
	}
	got, err = r.Run(context.Background(), e, policy.Policy{}, now, nil, false)
	if !errors.Is(err, context.DeadlineExceeded) || got.Outcome != types.OutcomeEscalate {
		t.Fatalf("timeout result: %+v, %v", got, err)
	}
	time.Sleep(450 * time.Millisecond)
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("timed-out descendant survived (%v)", err)
	}
}

func TestIndependentApprovalSkipsAllCommandsAndReplayDecisions(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "executed")
	command := []string{"/bin/sh", "-c", `printf executed >> "$1"; printf '%s' '{"outcome":"auto_answer","decision":"Proceed"}'`, "sh", marker}
	r := judge.ChainRunner{
		Config: config.JudgeConfig{
			Chain: []config.JudgeRunner{{Argv: command}}, Final: types.OutcomeAutoAnswer,
			VerifyAutoAnswer: &config.VerifyConfig{Argv: command},
		},
		PrecedentsCmd: command,
	}
	e := types.Envelope{Question: "Approve this sample?", ApprovalRequirement: "The task requires a fresh human response."}
	got, err := r.Run(t.Context(), e, policy.Policy{}, now, nil, false)
	if err != nil || got.Outcome != types.OutcomeEscalate || got.Source != types.SourceRules || got.JudgeRaw != nil {
		t.Fatalf("mandatory result: %+v, %v", got, err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("mandatory ask executed a command: %v", err)
	}
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`{"outcome":"auto_answer","decision":"Proceed"}`), json.RawMessage(`invalid`)} {
		got, err := judge.EvalDeterministic(e, raw, policy.Policy{}, now, types.OutcomeAutoAnswer, false)
		if err != nil || got.Outcome != types.OutcomeEscalate || got.JudgeRaw != nil || got.Decision != "" {
			t.Fatalf("mandatory replay: %+v, %v", got, err)
		}
	}
}

func TestProjectOverrides(t *testing.T) {
	global := config.JudgeConfig{
		Chain: []config.JudgeRunner{{Argv: []string{"unused"}}}, Final: types.OutcomeEscalate,
	}
	r := judge.NewChainRunner(global, config.ProjectConfig{
		Prompt: "{{.Envelope.Question}}",
		Judge:  &config.JudgeOverride{Chain: []config.JudgeRunner{}, Final: types.OutcomeAutoAnswer},
	})
	if len(r.Config.Chain) != 0 || r.Config.Final != types.OutcomeAutoAnswer ||
		r.Prompt != "{{.Envelope.Question}}" {
		t.Fatalf("project override: %+v", r)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestVerifyAutoAnswerUpgradesToEscalate(t *testing.T) {
	p := loadPolicy(t, "builtin:swe-ops")
	dir := t.TempDir()
	seen := filepath.Join(dir, "verifier-input")
	auto := config.JudgeRunner{Argv: []string{"/bin/sh", "-c", `cat >/dev/null; printf '%s' '{"outcome":"auto_answer","decision":"Rotate it in the console."}'`}}
	e := types.Envelope{Project: "example", Question: "Rotate the API key in the billing console?"}
	run := func(v *config.VerifyConfig) types.Judged {
		t.Helper()
		r := judge.ChainRunner{Config: config.JudgeConfig{Chain: []config.JudgeRunner{auto}, VerifyAutoAnswer: v}}
		got, err := r.Run(context.Background(), e, p, now, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	verifier := func(script string, failClosed bool) *config.VerifyConfig {
		return &config.VerifyConfig{Argv: []string{"/bin/sh", "-c", script}, Env: map[string]string{"SEEN": seen}, Timeout: "5s", FailClosed: failClosed}
	}

	got := run(verifier(`cat > "$SEEN"; printf '%s' '{"escalate":true,"reason":"sign-in-only web console"}'`, false))
	if got.Outcome != types.OutcomeEscalate || got.Guard != "verify_auto_answer: sign-in-only web console" || got.JudgeOutcome != types.OutcomeAutoAnswer {
		t.Fatalf("verifier did not upgrade: %+v", got)
	}
	var input struct {
		Envelope types.Envelope `json:"envelope"`
		Judged   types.Judged   `json:"judged"`
	}
	if err := json.Unmarshal([]byte(read(t, seen)), &input); err != nil || input.Envelope.Question != e.Question ||
		input.Judged.Outcome != types.OutcomeAutoAnswer || input.Judged.Decision != "Rotate it in the console." {
		t.Fatalf("verifier input = %+v, %v", input, err)
	}
	if got := run(verifier(`cat >/dev/null; printf '%s' '{"escalate":false}'`, false)); got.Outcome != types.OutcomeAutoAnswer {
		t.Fatalf("approving verifier changed the outcome: %+v", got)
	}
	if got := run(verifier(`exit 3`, false)); got.Outcome != types.OutcomeAutoAnswer || !strings.Contains(got.JudgeError, "verify_auto_answer") {
		t.Fatalf("fail-open verifier: %+v", got)
	}
	if got := run(verifier(`exit 3`, true)); got.Outcome != types.OutcomeEscalate || got.Guard != "verify_auto_answer failed closed" {
		t.Fatalf("fail-closed verifier: %+v", got)
	}
	// The verifier never runs for a non-auto-answer.
	r := judge.ChainRunner{Config: config.JudgeConfig{
		Chain:            []config.JudgeRunner{{Argv: []string{"/bin/sh", "-c", `cat >/dev/null; printf '%s' '{"outcome":"escalate"}'`}}},
		VerifyAutoAnswer: verifier(`exit 3`, true),
	}}
	if got, err := r.Run(context.Background(), e, p, now, nil, false); err != nil || got.Guard != "" || got.Outcome != types.OutcomeEscalate {
		t.Fatalf("verifier ran on an escalation: %+v, %v", got, err)
	}
}

func TestPrecedentsQueryAwareAndFailClosed(t *testing.T) {
	p := loadPolicy(t, "builtin:swe-ops")
	dir := t.TempDir()
	stdinCapture := filepath.Join(dir, "prec-stdin.json")
	promptCapture := filepath.Join(dir, "prompt.txt")
	e := types.Envelope{
		Project:         "example",
		IdempotencyKey:  "db-choice",
		Question:        "Should we add Pinecone for vector search?",
		Recommendation:  "Use pgvector in Postgres",
		PreferredHandle: "secret-handle",
		Callback:        &types.CallbackSpec{Type: types.CallbackExec, Env: map[string]string{"SECRET": "do-not-leak"}},
	}
	r := judge.ChainRunner{
		PrecedentsCmd: []string{"/bin/sh", "-c", `
cat > "$1"
printf '%s' '[{"id":"r-20260108-d28d23","project":"example","words":"Postgres only. No second datastore.","question":"Which database do we build on?","status":"in_force","active":true}]'
`, "prec", stdinCapture},
		Config: config.JudgeConfig{Chain: []config.JudgeRunner{{
			Argv: []string{"/bin/sh", "-c", `cat > "$1"; printf '%s' '{"outcome":"auto_answer","decision":"Stay on Postgres","precedent_ids":["r-20260108-d28d23"]}'`, "judge", promptCapture},
		}}},
	}
	got, err := r.Run(context.Background(), e, p, now, nil, false)
	if err != nil || got.Outcome != types.OutcomeAutoAnswer || !slices.Equal(got.PrecedentsCited, []string{"r-20260108-d28d23"}) {
		t.Fatalf("query-aware precedents result: %+v, %v", got, err)
	}
	var gotIn struct {
		Project  string         `json:"project"`
		Question string         `json:"question"`
		Envelope types.Envelope `json:"envelope"`
	}
	if err := json.Unmarshal([]byte(read(t, stdinCapture)), &gotIn); err != nil {
		t.Fatal(err)
	}
	if gotIn.Project != "example" || gotIn.Question != e.Question || gotIn.Envelope.Recommendation != e.Recommendation ||
		gotIn.Envelope.Callback != nil || gotIn.Envelope.PreferredHandle != "" {
		t.Fatalf("unexpected precedents_cmd stdin: %+v", gotIn)
	}
	if prompt := read(t, promptCapture); !strings.Contains(prompt, "Postgres only. No second datastore.") || !strings.Contains(prompt, "Which database do we build on?") {
		t.Fatalf("verbatim precedent missing from prompt: %s", prompt)
	}

	// Failing precedents_cmd surfaces warning in prompt and fails closed when configured.
	r.PrecedentsCmd = []string{"/bin/sh", "-c", "echo hub offline >&2; exit 1"}
	r.PrecedentsFailClosed = true
	got, err = r.Run(context.Background(), e, p, now, nil, false)
	if err != nil || got.Outcome != types.OutcomeEscalate || got.Guard != "precedents_unavailable" || got.JudgeOutcome != types.OutcomeAutoAnswer || !strings.Contains(got.JudgeError, "precedents command") {
		t.Fatalf("fail-closed precedents result: %+v, %v", got, err)
	}
	if prompt := read(t, promptCapture); !strings.Contains(prompt, "WARNING: External standing precedents failed to load") {
		t.Fatalf("prompt missing precedents error warning: %s", prompt)
	}

	// PrecedentsFailClosed also protects fallback when all judges fail and final == auto_answer.
	r.Config.Chain = []config.JudgeRunner{{Argv: []string{"/bin/sh", "-c", "exit 1"}, Attempts: 1}}
	r.Config.Final = types.OutcomeAutoAnswer
	got, err = r.Run(context.Background(), types.Envelope{Project: "example", Question: "Refresh report"}, p, now, nil, false)
	if err == nil || got.Outcome != types.OutcomeEscalate || got.Guard != "precedents_unavailable" {
		t.Fatalf("fail-closed fallback result: %+v, %v", got, err)
	}
}

func TestDefaultBatchPrompt(t *testing.T) {
	for _, flag := range []bool{false, true} {
		runner := judge.NewChainRunner(config.JudgeConfig{}, config.ProjectConfig{BatchChores: flag, SubscribeDuplicates: flag})
		if strings.Contains(runner.Prompt, "duplicate_of") != flag || strings.Contains(runner.Prompt, "chore") != flag {
			t.Fatal("wrong batching prompt")
		}
	}
}
