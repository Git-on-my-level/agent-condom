// Package engine coordinates the single-node escalation lifecycle. Callers
// provide the policy evaluator and the adapters that drive human surfaces.
package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"sync"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

type EvaluationRequest struct {
	Escalation types.Escalation
	Precedents []types.Precedent
}

// JudgeEvaluator returns a normalized judgment with the raw judge receipt
// attached. Policy, class matching, and judge fallback belong to the evaluator.
type JudgeEvaluator interface {
	Evaluate(context.Context, EvaluationRequest) (types.Judged, error)
}

type RouteRequest struct {
	types.DeliverRequest
	AlertCondition string
}

type AlertNotification struct {
	ID         string
	Condition  string
	Packet     types.Escalation
	CallbackID string
	AnswerText string
	Error      string
}

// ChannelRouter implements one channel at a time, including driver selection,
// packet rendering, and admission checks. Find reconciles ambiguous deliveries.
// Withdraw and Alert should be safe to retry after a crash.
type ChannelRouter interface {
	Deliver(context.Context, string, RouteRequest) (types.DeliverResponse, error)
	Find(context.Context, string, types.FindRequest) (types.FindResponse, error)
	Withdraw(context.Context, string, types.WithdrawRequest) error
	Alert(context.Context, string, AlertNotification) error
}

type Options struct {
	// Config must be immutable for the lifetime of this Engine.
	Config          *config.Config
	Clock           types.Clock
	CallbackPresets map[string]types.CallbackSpec
	CallbackTimeout time.Duration
}

type Engine struct {
	db         *store.Store
	evaluator  JudgeEvaluator
	router     ChannelRouter
	opts       Options
	workerMu   sync.Mutex
	withdrawMu sync.Mutex
}

var ErrUnknownProject = errors.New("unknown_project")

func New(db *store.Store, evaluator JudgeEvaluator, router ChannelRouter, opts Options) (*Engine, error) {
	if db == nil || evaluator == nil || router == nil || opts.Config == nil {
		return nil, errors.New("store, evaluator, channel router, and config are required")
	}
	if opts.Clock == nil {
		opts.Clock = types.RealClock{}
	}
	if opts.CallbackTimeout <= 0 {
		opts.CallbackTimeout = 30 * time.Second
	}
	return &Engine{db: db, evaluator: evaluator, router: router, opts: opts}, nil
}

func (e *Engine) IntakeJSON(ctx context.Context, body io.Reader) (store.IntakeResult, error) {
	envelope, err := types.DecodeEnvelope(body)
	if err != nil {
		return store.IntakeResult{}, err
	}
	return e.Intake(ctx, envelope)
}

func (e *Engine) Intake(ctx context.Context, envelope types.Envelope) (store.IntakeResult, error) {
	project, ok := e.opts.Config.Projects[envelope.Project]
	if !ok && envelope.Project != "default" {
		return store.IntakeResult{}, ErrUnknownProject
	}
	result, err := e.db.CreateOrGetEscalation(ctx, envelope, project.Mode)
	if err == nil {
		e.tryWithdraw(ctx, result.Withdraw, "superseded")
	}
	return result, err
}

func (e *Engine) Resolve(ctx context.Context, id string, answer store.Resolution) (types.Escalation, error) {
	result, err := e.db.ResolveEscalation(ctx, id, answer)
	if err == nil {
		e.tryWithdraw(ctx, result.Withdraw, string(types.ClosedResolved))
	}
	return result.Escalation, err
}

func (e *Engine) Withdraw(ctx context.Context, id string) (types.Escalation, error) {
	return e.close(ctx, id, types.ClosedInfo{State: types.ClosedWithdrawn})
}

func (e *Engine) close(ctx context.Context, id string, closed types.ClosedInfo) (types.Escalation, error) {
	result, err := e.db.CloseEscalation(ctx, id, closed)
	if err == nil {
		e.tryWithdraw(ctx, result.Withdraw, string(closed.State))
	}
	return result.Escalation, err
}

// Run processes an immediate tick and then waits interval between ticks.
// ReportError, when supplied, receives transient worker errors.
func (e *Engine) Run(ctx context.Context, interval time.Duration, reportError func(error)) error {
	if interval <= 0 {
		return errors.New("tick interval must be positive")
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			if err := e.Tick(ctx); err != nil && reportError != nil {
				reportError(err)
			}
			timer.Reset(interval)
		}
	}
}

// Tick serializes worker side effects. The API's intake and answer transactions
// can proceed during a slow judge, driver call, or callback exec.
func (e *Engine) Tick(ctx context.Context) error {
	e.workerMu.Lock()
	defer e.workerMu.Unlock()
	// Retry previously pending withdrawals before processing new terminal
	// actions, which already get their own immediate attempt.
	return errors.Join(
		e.recoverWithdrawals(ctx),
		e.expire(ctx),
		e.work(ctx),
		e.runCallbacks(ctx),
		e.syncBreakerAlerts(ctx),
		e.runAlerts(ctx),
		e.db.AppendCorpus(ctx),
	)
}

func (e *Engine) expire(ctx context.Context) error {
	list, err := e.db.Expired(ctx)
	if err != nil {
		return err
	}
	var all error
	for _, item := range list {
		_, err := e.close(ctx, item.ID, types.ClosedInfo{State: types.ClosedExpired})
		all = errors.Join(all, ignoreClosed(err))
	}
	return all
}

func (e *Engine) work(ctx context.Context) error {
	queue, err := e.db.WorkQueue(ctx)
	if err != nil {
		return err
	}
	priority := func(item types.Escalation) bool {
		return item.Envelope.P0 || e.bypassRoute(item.Envelope) != nil
	}
	sort.SliceStable(queue, func(i, j int) bool {
		return priority(queue[i]) && !priority(queue[j])
	})
	var all error
	for _, item := range queue {
		if ctx.Err() != nil {
			return errors.Join(all, ctx.Err())
		}
		if err := ignoreClosed(e.process(ctx, item)); err != nil {
			all = errors.Join(all, fmt.Errorf("process %s: %w", item.ID, err))
		}
	}
	return all
}

func ignoreClosed(err error) error {
	var closed *store.AlreadyClosedError
	if errors.As(err, &closed) || errors.Is(err, store.ErrNotFound) {
		return nil
	}
	return err
}

func (e *Engine) process(ctx context.Context, item types.Escalation) error {
	if item.Mode == config.ModeOff {
		_, err := e.close(ctx, item.ID, types.ClosedInfo{State: types.ClosedShadowed, Reason: "mode is off"})
		return err
	}
	bypass := e.bypassRoute(item.Envelope)
	if item.Judged == nil {
		judged, skipped, err := e.evaluate(ctx, item, bypass != nil)
		if err != nil {
			return err
		}
		if skipped {
			_, err := e.close(ctx, item.ID, types.ClosedInfo{
				State: types.ClosedShadowed, Reason: "daily shadow budget exhausted",
			})
			return err
		}
		if err := e.db.SaveJudgment(ctx, item.ID, judged); err != nil {
			return err
		}
		item.Judged = &judged
	}
	if item.Mode != config.ModeLive {
		_, err := e.close(ctx, item.ID, types.ClosedInfo{State: types.ClosedShadowed})
		return err
	}
	switch item.Judged.Outcome {
	case types.OutcomeAutoAnswer:
		_, err := e.close(ctx, item.ID, types.ClosedInfo{
			State: types.ClosedAutoAnswered, Text: item.Judged.Decision,
		})
		return err
	case types.OutcomeBounce:
		if item.State == types.StateReceived {
			count, err := e.db.RecentBounces(ctx, item.Envelope)
			if err != nil {
				return err
			}
			if count < 2 {
				_, err := e.close(ctx, item.ID, types.ClosedInfo{
					State: types.ClosedBounced, Text: item.Judged.Decision,
				})
				return err
			}
		}
		return e.route(ctx, item, e.opts.Config.Alerts.Chain, "bounce_loop")
	case types.OutcomeEscalate:
		if bypass == nil {
			bypass = e.matchRoute(item.Envelope, item.Judged.Urgency, false)
		}
		if bypass == nil {
			return e.route(ctx, item, nil, "")
		}
		return e.route(ctx, item, bypass.Chain, "")
	default:
		return fmt.Errorf("unsupported judged outcome %q", item.Judged.Outcome)
	}
}

func (e *Engine) evaluate(ctx context.Context, item types.Escalation, bypass bool) (types.Judged, bool, error) {
	if bypass {
		return types.Judged{
			Outcome: types.OutcomeEscalate, Urgency: types.UrgencyBlocking,
			Source: types.SourceRules, Guard: "judge_disabled",
		}, false, nil
	}
	precedents, err := e.db.ActivePrecedents(ctx, item.Project)
	if err != nil {
		return types.Judged{}, false, err
	}
	if item.Mode != config.ModeLive {
		limit := e.opts.Config.Judge.ShadowPerDay
		if override := e.opts.Config.Projects[item.Project].Judge; override != nil && override.ShadowPerDay != nil {
			limit = *override.ShadowPerDay
		}
		ok, err := e.db.ReserveShadowEvaluation(ctx, limit)
		if err != nil || !ok {
			return types.Judged{}, !ok, err
		}
	}
	judged, err := e.evaluator.Evaluate(ctx, EvaluationRequest{Escalation: item, Precedents: precedents})
	if err != nil {
		return types.Judged{}, false, err
	}
	switch judged.Outcome {
	case types.OutcomeAutoAnswer, types.OutcomeEscalate:
	case types.OutcomeBounce:
		if item.Envelope.P0 || item.Envelope.EffectiveKind() != types.DefaultKind {
			judged.Outcome = types.OutcomeEscalate
			judged.Guard = "bounce_ineligible"
		}
	default:
		return types.Judged{}, false, fmt.Errorf("unsupported judged outcome %q", judged.Outcome)
	}
	if item.Envelope.P0 {
		judged.Urgency = types.UrgencyBlocking
	}
	if judged.Urgency == "" {
		judged.Urgency = types.UrgencyAsync
	}
	return judged, false, nil
}

func (e *Engine) bypassRoute(envelope types.Envelope) *config.Route {
	urgency := types.UrgencyAsync
	if envelope.P0 {
		urgency = types.UrgencyBlocking
	}
	route := e.matchRoute(envelope, urgency, true)
	if route != nil && route.Judge != nil && !*route.Judge {
		return route
	}
	return nil
}

func (e *Engine) matchRoute(envelope types.Envelope, urgency types.Urgency, preliminary bool) *config.Route {
	routes := e.opts.Config.Projects[envelope.Project].Routes
	for _, route := range routes {
		if route.Kind != "" && route.Kind != envelope.EffectiveKind() || route.P0 != nil && *route.P0 != envelope.P0 {
			continue
		}
		matchedUrgency := urgency
		if preliminary && route.Judge != nil && !*route.Judge {
			matchedUrgency = types.UrgencyBlocking
		}
		if route.Urgency == "" || route.Urgency == matchedUrgency {
			return &route
		}
	}
	return nil
}
