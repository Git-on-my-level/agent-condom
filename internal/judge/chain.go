package judge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/policy"
	"github.com/Git-on-my-level/agent-condom/internal/types"
	"github.com/Git-on-my-level/agent-condom/packs"
)

const (
	defaultJudgeTimeout     = 10 * time.Minute
	defaultPrecedentTimeout = 5 * time.Second
)

// ChainRunner executes judges for one project. Prompt is a Go text template.
// PrecedentsCmd receives a JSON object with project, classes, question, and the
// sanitized envelope on stdin and returns a JSON array of types.Precedent on stdout.
type ChainRunner struct {
	Config               config.JudgeConfig
	Prompt               string
	StaticPrecedents     []config.StaticPrecedent
	PrecedentsCmd        []string
	PrecedentsTimeout    time.Duration
	PrecedentsFailClosed bool
}

// NewChainRunner applies the project's judge settings. Project.Prompt is an
// inline Go text template.
func NewChainRunner(global config.JudgeConfig, project config.ProjectConfig) ChainRunner {
	if override := project.Judge; override != nil {
		if override.Chain != nil {
			global.Chain = override.Chain
		}
		if override.Final != "" {
			global.Final = override.Final
		}
		if override.Concurrency != nil {
			global.Concurrency = *override.Concurrency
		}
		if override.ShadowPerDay != nil {
			global.ShadowPerDay = *override.ShadowPerDay
		}
	}
	var precTimeout time.Duration
	if project.PrecedentsTimeout != "" {
		if d, err := time.ParseDuration(project.PrecedentsTimeout); err == nil && d > 0 {
			precTimeout = d
		}
	}
	prompt := project.Prompt
	if prompt == "" && (project.BatchChores || project.SubscribeDuplicates) {
		prompt = packs.DefaultJudgePrompt()
		if project.BatchChores {
			prompt += "\nAdditional allowed outcome: chore. Return it with cannot_execute true, instead of escalate, for nonurgent hands-on steps that no agent can run and that need no new approval or choice. This includes routine or read-only local commands on a machine or user session no agent can reach. Supply the exact steps in recommendation. If the request also needs an approval or a choice, return escalate, not chore."
		}
		if project.SubscribeDuplicates {
			prompt += "\nOn escalate only, set duplicate_of to the exact original escalation ID supplied by the decision history hook for an identical decision, scope and time window. Never invent an ID. If unsure or history is absent, omit duplicate_of."
		}
	}
	return ChainRunner{
		Config: global, Prompt: prompt,
		StaticPrecedents: project.Precedents, PrecedentsCmd: project.PrecedentsCmd,
		PrecedentsTimeout: precTimeout, PrecedentsFailClosed: project.PrecedentsFailClosed,
	}
}

// Run returns the guarded decision. If no configured judge succeeds, the
// receipt contains the normalized fallback and the error reports why the
// chain failed. A skipped or empty chain applies the rules without exec.
func (r ChainRunner) Run(ctx context.Context, e types.Envelope, p policy.Policy, now time.Time, local []types.Precedent, routeSkipJudge bool) (types.Judged, error) {
	a := policy.Analyze(e, p, now)
	final := r.Config.Final
	if final == types.OutcomeHold && len(r.Config.Chain) == 0 && e.ApprovalRequirement == "" && !routeSkipJudge {
		return r.fallback(e, a, final, false, errors.New("no judge configured"))
	}
	if e.ApprovalRequirement != "" || routeSkipJudge || len(r.Config.Chain) == 0 {
		return policy.Normalize(e, nil, a, final, routeSkipJudge), nil
	}
	precedents, hookErr := r.precedents(ctx, e, a, now, local)
	var precErrText string
	if hookErr != nil {
		precErrText = hookErr.Error()
	}
	prompt, err := RenderPromptWithError(r.Prompt, e, a, p, now, precedents, precErrText)
	if err != nil {
		return r.fallback(e, a, final, hookErr != nil, errors.Join(hookErr, err))
	}

	var failures []error
	if hookErr != nil {
		failures = append(failures, hookErr)
	}
	for i, entry := range r.Config.Chain {
		timeout, err := runnerTimeout(entry.Timeout)
		if err != nil {
			failures = append(failures, fmt.Errorf("judge %d: %w", i, err))
			continue
		}
		attempts := entry.Attempts
		if attempts <= 0 {
			attempts = 2
		}
		for attempt := 1; attempt <= attempts; attempt++ {
			if ctx.Err() != nil {
				return r.fallback(e, a, final, hookErr != nil, errors.Join(append(failures, ctx.Err())...))
			}
			out, err := runAttempt(ctx, entry, timeout, e, prompt)
			if err == nil {
				var output types.JudgeOutput
				var raw json.RawMessage
				output, raw, err = ExtractDecision(out)
				if err == nil {
					j := normalize(e, output, raw, a, final)
					j.JudgeIndex = &i
					j.PrecedentsCited = slices.DeleteFunc(j.PrecedentsCited, func(id string) bool {
						return !slices.ContainsFunc(precedents, func(rule types.Precedent) bool { return rule.ID == id })
					})
					if hookErr != nil {
						j.JudgeError = hookErr.Error()
						if r.PrecedentsFailClosed && j.Outcome == types.OutcomeAutoAnswer {
							j.Outcome = types.OutcomeEscalate
							j.Guard = "precedents_unavailable"
						}
					}
					verifyAutoAnswer(ctx, r.Config.VerifyAutoAnswer, e, &j)
					return j, nil
				}
			}
			failures = append(failures, fmt.Errorf("judge %d attempt %d: %w", i, attempt, err))
		}
	}
	return r.fallback(e, a, final, hookErr != nil, errors.Join(failures...))
}

func (r ChainRunner) fallback(e types.Envelope, a policy.Analysis, final types.Outcome, precedentsFailed bool, err error) (types.Judged, error) {
	j := policy.Normalize(e, nil, a, final, false)
	if precedentsFailed && r.PrecedentsFailClosed && j.Outcome == types.OutcomeAutoAnswer {
		j.Outcome = types.OutcomeEscalate
		j.Guard = "precedents_unavailable"
	}
	j.JudgeError = err.Error()
	return j, err
}

func runnerTimeout(value string) (time.Duration, error) {
	if value == "" {
		return defaultJudgeTimeout, nil
	}
	timeout, err := time.ParseDuration(value)
	if err != nil || timeout <= 0 {
		return 0, fmt.Errorf("invalid timeout %q", value)
	}
	return timeout, nil
}

func runAttempt(ctx context.Context, entry config.JudgeRunner, timeout time.Duration, e types.Envelope, prompt string) (string, error) {
	argv := entry.Argv
	if slices.ContainsFunc(argv, func(arg string) bool { return strings.Contains(arg, "{request_file}") }) {
		dir, err := os.MkdirTemp("", "acdm-judge-")
		if err != nil {
			return "", err
		}
		defer os.RemoveAll(dir)
		path := filepath.Join(dir, "request.json")
		if err := writeRequest(path, e); err != nil {
			return "", err
		}
		argv = slices.Clone(argv)
		for i := range argv {
			argv[i] = strings.ReplaceAll(argv[i], "{request_file}", path)
		}
	}
	return execute(ctx, argv, entry.Env, prompt, timeout)
}

func writeRequest(path string, e types.Envelope) error {
	var key [16]byte
	if _, err := rand.Read(key[:]); err != nil {
		return err
	}
	payload := struct {
		Request    types.Envelope `json:"request"`
		RequestKey string         `json:"request_key"`
	}{judgeEnvelope(e), "acdm-" + hex.EncodeToString(key[:])}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0600)
}

func (r ChainRunner) precedents(ctx context.Context, e types.Envelope, a policy.Analysis, now time.Time, local []types.Precedent) ([]types.Precedent, error) {
	var external []types.Precedent
	var err error
	if len(r.PrecedentsCmd) > 0 {
		external, err = r.externalPrecedents(ctx, e, a.Classes)
	}
	standing := make([]types.Precedent, 0, len(r.StaticPrecedents)+len(local))
	for _, rule := range r.StaticPrecedents {
		standing = append(standing, types.Precedent{
			ID: rule.ID, Project: e.Project, Classes: rule.Classes, RuleText: rule.RuleText, Active: true,
		})
	}
	standing = append(standing, local...)
	localSorted := standing[len(r.StaticPrecedents):]
	slices.SortStableFunc(localSorted, func(a, b types.Precedent) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return selectPrecedents(e, a.Classes, now, external, standing), err
}

func (r ChainRunner) externalPrecedents(ctx context.Context, e types.Envelope, classes []string) ([]types.Precedent, error) {
	timeout := r.PrecedentsTimeout
	if timeout <= 0 {
		timeout = defaultPrecedentTimeout
	}
	sanitized := judgeEnvelope(e)
	input, err := json.Marshal(struct {
		Project  string         `json:"project"`
		Classes  []string       `json:"classes"`
		Question string         `json:"question"`
		Envelope types.Envelope `json:"envelope"`
	}{sanitized.Project, classes, sanitized.Question, sanitized})
	if err != nil {
		return nil, err
	}
	stdout, err := execute(ctx, r.PrecedentsCmd, nil, string(input), timeout)
	if err != nil {
		return nil, fmt.Errorf("precedents command: %w", err)
	}
	var rules []types.Precedent
	if err := json.Unmarshal([]byte(stdout), &rules); err != nil {
		return nil, fmt.Errorf("decode precedents command output: %w", err)
	}
	return rules, nil
}

// EvalDeterministic replays a raw decision, or a rules-only receipt when raw
// is empty or JSON null. It never starts a command or loads current precedents.
func EvalDeterministic(e types.Envelope, raw json.RawMessage, p policy.Policy, now time.Time, final types.Outcome, routeSkipJudge bool) (types.Judged, error) {
	a := policy.Analyze(e, p, now)
	text := strings.TrimSpace(string(raw))
	if e.ApprovalRequirement != "" || routeSkipJudge || text == "" || text == "null" {
		return policy.Normalize(e, nil, a, final, routeSkipJudge), nil
	}
	output, decision, err := ExtractDecision(text)
	if err != nil {
		return policy.Normalize(e, nil, a, final, false), err
	}
	return normalize(e, output, decision, a, final), nil
}

func normalize(e types.Envelope, output types.JudgeOutput, raw json.RawMessage, a policy.Analysis, final types.Outcome) types.Judged {
	j := policy.Normalize(e, &output, a, final, false)
	j.JudgeRaw = raw
	for _, id := range output.PrecedentIDs {
		if id != "" && !slices.Contains(j.PrecedentsCited, id) {
			j.PrecedentsCited = append(j.PrecedentsCited, id)
		}
	}
	return j
}
