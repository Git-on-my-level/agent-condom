package app

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/cli"
	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/engine"
	"github.com/Git-on-my-level/agent-condom/internal/judge"
	"github.com/Git-on-my-level/agent-condom/internal/policy"
	"github.com/Git-on-my-level/agent-condom/internal/replay"
	"github.com/Git-on-my-level/agent-condom/internal/router"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

type projectEvaluator struct {
	policy policy.Policy
	judge  judge.ChainRunner
	routes []config.Route
}

type evaluator struct {
	projects map[string]projectEvaluator
	clock    types.Clock
}

func newEvaluator(cfg *config.Config, clock types.Clock) (*evaluator, error) {
	projects := make(map[string]projectEvaluator, len(cfg.Projects)+1)
	names := []string{"default"}
	for name := range cfg.Projects {
		if name != "default" {
			names = append(names, name)
		}
	}
	for _, name := range names {
		pack, err := policy.LoadProject(*cfg, name)
		if err != nil {
			return nil, fmt.Errorf("project %s: %w", name, err)
		}
		project := cfg.Projects[name]
		projects[name] = projectEvaluator{pack, judge.NewChainRunner(cfg.Judge, project), project.Routes}
	}
	return &evaluator{projects: projects, clock: clock}, nil
}

// useStateOverrides feeds the node's own overrides.jsonl (cannot_execute
// records) to projects that do not name an overrides source.
func (e *evaluator) useStateOverrides(dir string) {
	for name, project := range e.projects {
		if project.judge.OverridesFile == "" && len(project.judge.OverridesCmd) == 0 {
			project.judge.OverridesFile = filepath.Join(dir, engine.OverridesFile)
			e.projects[name] = project
		}
	}
}

func (e *evaluator) Evaluate(ctx context.Context, req engine.EvaluationRequest) (types.Judged, error) {
	return e.run(ctx, req.Escalation.Envelope, e.clock.Now(), req.Precedents, cli.EvalOptions{})
}

func (e *evaluator) EvaluateRules(ctx context.Context, env types.Envelope) (types.Judged, error) {
	return e.run(ctx, env, e.clock.Now(), nil, cli.EvalOptions{NoJudge: true})
}

func (e *evaluator) run(ctx context.Context, env types.Envelope, now time.Time, local []types.Precedent, opts cli.EvalOptions) (types.Judged, error) {
	project, ok := e.projects[env.Project]
	if !ok {
		return types.Judged{}, fmt.Errorf("%w: %q", engine.ErrUnknownProject, env.Project)
	}
	now = now.UTC()
	skip := router.BypassRoute(project.routes, env) != nil
	var judged types.Judged
	if opts.NoJudge {
		var err error
		judged, err = judge.EvalDeterministic(env, opts.JudgeRaw, project.policy, now, project.judge.Config.Final, skip)
		if err != nil {
			return types.Judged{}, err
		}
	} else {
		// ChainRunner records runner failures on the normalized fallback.
		runner := project.judge
		if opts.NoVerify {
			runner.Config.VerifyAutoAnswer = nil
		}
		judged, _ = runner.Run(ctx, env, project.policy, now, local, skip)
	}
	if err := ctx.Err(); err != nil {
		return types.Judged{}, err
	}
	if chain := router.EscalationChain(project.routes, env, judged); len(chain) > 0 {
		judged.Route = chain[0]
	}
	judged.EvaluatedAt = &now
	return judged, nil
}

func (r Runtime) Eval(ctx context.Context, cfg *config.Config, env types.Envelope, opts cli.EvalOptions) (types.Judged, error) {
	e, err := newEvaluator(cfg, r.clock())
	if err != nil {
		return types.Judged{}, err
	}
	return e.run(ctx, env, e.clock.Now(), nil, opts)
}

type replayEvaluator struct{ *evaluator }

func (e replayEvaluator) Evaluate(ctx context.Context, entry types.CorpusEntry, rejudge bool) (types.Judged, string, error) {
	now := e.clock.Now()
	if entry.EvaluatedAt != nil {
		now = *entry.EvaluatedAt
	}
	judged, err := e.run(ctx, entry.Envelope, now, nil, cli.EvalOptions{NoJudge: !rejudge, JudgeRaw: entry.JudgeRaw, NoVerify: true})
	return judged, judged.Route, err
}

func (r Runtime) ReplayEvaluator(_ context.Context, cfg *config.Config) (replay.Evaluator, error) {
	e, err := newEvaluator(cfg, r.clock())
	if err != nil {
		return nil, err
	}
	return replayEvaluator{e}, nil
}

var _ engine.JudgeEvaluator = (*evaluator)(nil)
