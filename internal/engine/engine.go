// Package engine coordinates the single-node escalation lifecycle. Callers
// provide the policy evaluator and the adapters that drive human surfaces.
package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/driver"
	"github.com/Git-on-my-level/agent-condom/internal/router"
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

// RulesEvaluator preserves deterministic classes on judge-disabled routes.
type RulesEvaluator interface {
	EvaluateRules(context.Context, types.Envelope) (types.Judged, error)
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

// ChannelPoller is an optional trusted read path for local drivers.
type ChannelPoller interface {
	PollAll(context.Context, []types.Delivery) (map[string]types.PollResult, error)
}

type Options struct {
	// Config must be immutable for the lifetime of this Engine.
	Config          *config.Config
	Clock           types.Clock
	CallbackPresets map[string]types.CallbackSpec
	CallbackTimeout time.Duration
	// AsyncWithdraw leaves remote side effects to the durable worker queue.
	AsyncWithdraw bool
	// StateDir holds shadow-audit.jsonl. Empty disables shadow audits.
	StateDir string
}

type Engine struct {
	db         *store.Store
	evaluator  JudgeEvaluator
	router     ChannelRouter
	opts       Options
	wake       chan struct{}
	deskAfter  map[string]time.Time
	workerMu   sync.Mutex
	deferredBy map[string]string // Admission decisions for the current tick, keyed by escalation.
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
	return &Engine{db: db, evaluator: evaluator, router: router, opts: opts, wake: make(chan struct{}, 1), deskAfter: make(map[string]time.Time)}, nil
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
	result, err := e.db.CreateOrGetEscalationTTL(ctx, envelope, project.Mode, project.HumanTTL())
	if err == nil && !e.opts.AsyncWithdraw {
		e.tryWithdraw(ctx, result.Withdraw, "superseded")
	}
	return result, err
}

func (e *Engine) Resolve(ctx context.Context, id string, answer store.Resolution) (types.Escalation, error) {
	result, err := e.db.ResolveEscalation(ctx, id, answer)
	if err == nil {
		if !e.opts.AsyncWithdraw {
			e.tryWithdraw(ctx, result.Withdraw, string(types.ClosedResolved))
		}
		if result.Precedent != nil {
			e.NotifyPrecedent(*result.Precedent)
		}
	}
	return result.Escalation, err
}

func (e *Engine) Withdraw(ctx context.Context, id string) (types.Escalation, error) {
	return e.WithdrawWithReason(ctx, id, "")
}

func (e *Engine) WithdrawWithReason(ctx context.Context, id, reason string) (types.Escalation, error) {
	closed := types.ClosedInfo{State: types.ClosedWithdrawn, Reason: cmp.Or(strings.TrimSpace(reason), "withdrawn by requester")}
	if e.opts.AsyncWithdraw {
		result, err := e.db.CloseEscalation(ctx, id, closed)
		return result.Escalation, err
	}
	return e.close(ctx, id, closed)
}

func (e *Engine) hasSyncExternalDesk() bool {
	for _, ch := range e.opts.Config.Channels {
		if ch.IsDesk() && ch.Options["sync_external"] == true {
			return true
		}
	}
	return false
}

func (e *Engine) multicaFallback(env types.Envelope) *types.CallbackSpec {
	if !e.hasSyncExternalDesk() || !driver.HasMulticaIssue(env) {
		return nil
	}
	if env.Callback != nil && env.Callback.Type != types.CallbackWait {
		return nil
	}
	return &types.CallbackSpec{Type: "multica"}
}

func (e *Engine) close(ctx context.Context, id string, closed types.ClosedInfo) (types.Escalation, error) {
	var fallback *types.CallbackSpec
	if e.hasSyncExternalDesk() {
		item, err := e.db.GetEscalation(ctx, id)
		if err != nil {
			return types.Escalation{}, err
		}
		fallback = e.multicaFallback(item.Envelope)
	}
	result, err := e.db.CloseWithCallback(ctx, id, closed, fallback)
	if err == nil {
		e.tryWithdraw(ctx, result.Withdraw, cmp.Or(closed.Reason, string(closed.State)))
	}
	return result.Escalation, err
}

// WakeANX coalesces webhook retries while a worker tick is already pending.
func (e *Engine) WakeANX() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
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
		wake := false
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		case <-e.wake:
			wake = true
		}
		if err := e.tick(ctx, wake); err != nil && reportError != nil {
			reportError(err)
		}
		timer.Reset(interval)
	}
}

// Tick serializes worker side effects. The API's intake and answer transactions
// can proceed during a slow judge, driver call, or callback exec.
func (e *Engine) Tick(ctx context.Context) error { return e.tick(ctx, false) }

func (e *Engine) tick(ctx context.Context, wake bool) error {
	e.workerMu.Lock()
	defer e.workerMu.Unlock()
	e.deferredBy = make(map[string]string)
	// Retry previously pending withdrawals before processing new terminal
	// actions, which already get their own immediate attempt.
	return errors.Join(
		e.recoverWithdrawals(ctx),
		e.expire(ctx),
		e.poll(ctx, wake),
		e.ageStale(ctx),
		e.work(ctx),
		e.runCallbacks(ctx),
		e.syncBreakerAlerts(ctx),
		e.syncJudgeOutage(ctx),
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
		_, err := e.close(ctx, item.ID, types.ClosedInfo{State: types.ClosedExpired, Reason: "human response window expired"})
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
		return item.Envelope.P0 || item.Envelope.ApprovalRequirement != "" || e.bypassRoute(item.Envelope) != nil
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
	retry := item.Judged != nil && item.Judged.Outcome == types.OutcomeHold
	if retry && e.opts.Clock.Now().Before(item.UpdatedAt.Add(time.Minute)) {
		return nil
	}
	if item.Judged == nil || retry {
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
		if judged.Outcome == types.OutcomeHold && item.Mode == config.ModeLive {
			return e.db.SaveJudgment(ctx, item.ID, judged)
		}
		if retry {
			if err := e.db.ExtendExpiry(ctx, item.ID, e.opts.Clock.Now().Add(24*time.Hour)); err != nil {
				return err
			}
		}
		judged.ReturnOption = strings.TrimSpace(e.opts.Config.Projects[item.Project].ReturnOption)
		if err := e.prepareBatch(ctx, item, &judged); err != nil {
			return err
		}
		if chain := e.escalationChain(item.Envelope, judged); len(chain) > 0 {
			judged.Route = chain[0]
		}
		if err := e.db.SaveJudgment(ctx, item.ID, judged); err != nil {
			return err
		}
		item.Judged = &judged
		if item.Mode == config.ModeLive {
			e.shadowAudit(item, judged)
		}
	}
	if item.Mode != config.ModeLive {
		_, err := e.close(ctx, item.ID, types.ClosedInfo{State: types.ClosedShadowed})
		return err
	}
	if id := item.Judged.DuplicateOf; id != "" {
		return e.followDecision(ctx, item, id)
	}
	switch item.Judged.Outcome {
	case types.OutcomeChore:
		_, err := e.close(ctx, item.ID, types.ClosedInfo{State: types.ClosedChore, Reason: "Awaiting hands-on work. No approval granted."})
		return err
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
		return e.route(ctx, item, e.escalationChain(item.Envelope, *item.Judged), "")
	default:
		return fmt.Errorf("unsupported judged outcome %q", item.Judged.Outcome)
	}
}

func (e *Engine) evaluate(ctx context.Context, item types.Escalation, bypass bool) (types.Judged, bool, error) {
	if item.Envelope.ApprovalRequirement != "" {
		return types.Judged{
			Outcome: types.OutcomeEscalate, Urgency: types.UrgencyBlocking,
			Source: types.SourceRules, Guard: "independent human approval required",
		}, false, nil
	}
	if bypass {
		if rules, ok := e.evaluator.(RulesEvaluator); ok {
			judged, err := rules.EvaluateRules(ctx, item.Envelope)
			return judged, false, err
		}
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
	case types.OutcomeAutoAnswer, types.OutcomeEscalate, types.OutcomeHold, types.OutcomeChore:
	case types.OutcomeBounce:
		if item.Envelope.P0 || item.Envelope.EffectiveKind() != types.DefaultKind {
			judged.Outcome = types.OutcomeEscalate
			judged.Guard = "bounce_ineligible"
		}
	default:
		return types.Judged{}, false, fmt.Errorf("unsupported judged outcome %q", judged.Outcome)
	}
	if guard := judged.Override(); guard != "" {
		switch {
		case judged.Outcome == types.OutcomeBounce:
			judged.Decision = "Guard " + guard + " returned this request for correction."
			if len(judged.Missing) > 0 {
				judged.Decision = "Guard " + guard + " requires " + strings.TrimRight(strings.Join(judged.Missing, ", "), ".") + "."
			}
		case judged.JudgeOutcome == types.OutcomeAutoAnswer && !judged.CannotExecute:
			var raw types.JudgeOutput
			if json.Unmarshal(judged.JudgeRaw, &raw) == nil && raw.Outcome == types.OutcomeAutoAnswer && !raw.BlockingNow {
				judged.Urgency = types.UrgencyAsync
			}
		}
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
	return router.BypassRoute(e.opts.Config.Projects[envelope.Project].Routes, envelope)
}

func (e *Engine) escalationChain(envelope types.Envelope, judged types.Judged) []string {
	return router.EscalationChain(e.opts.Config.Projects[envelope.Project].Routes, envelope, judged)
}

func (e *Engine) poll(ctx context.Context, wake bool) error {
	backlog, feedErr := e.deskEvents(ctx, wake)
	poller, ok := e.router.(ChannelPoller)
	if !ok {
		return feedErr
	}
	active, err := e.db.ActiveDeliveries(ctx)
	if err != nil || len(active) == 0 {
		return errors.Join(feedErr, err)
	}
	// Do not let a newer snapshot close a thread before its queued replies.
	active = slices.DeleteFunc(active, func(d types.Delivery) bool { return backlog[d.Channel] })
	results, err := poller.PollAll(ctx, active)
	for _, d := range active {
		poll, exists := results[d.DeliveryID]
		if !exists {
			continue
		}
		if !e.opts.Config.Channels[d.Channel].IsDesk() {
			poll.Expired, poll.PendingFollowUp, poll.Desk, poll.Version = false, nil, nil, 0
		}
		applyErr := e.applyResult(ctx, d, poll, nil)
		err = errors.Join(err, ignoreClosed(applyErr))
	}
	return errors.Join(feedErr, err)
}
