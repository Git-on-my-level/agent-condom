package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/api"
	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/driver"
	"github.com/Git-on-my-level/agent-condom/internal/engine"
	"github.com/Git-on-my-level/agent-condom/internal/peer"
	"github.com/Git-on-my-level/agent-condom/internal/policy"
	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

type service struct {
	db     *store.Store
	engine *engine.Engine
	cfg    *config.Config
	clock  types.Clock
	node   string
	home   *peer.HomeDispatch
	relay  *peer.AnswerRelay
}

func (s service) WakeANX() { s.engine.WakeANX() }

func (s service) Submit(ctx context.Context, env types.Envelope) (types.Escalation, bool, error) {
	for i, a := range env.Attachments {
		if a.ID == "" && !filepath.IsAbs(a.Path) {
			return types.Escalation{}, false, fmt.Errorf("%w: attachments[%d].path must be absolute", api.ErrInvalid, i)
		}
	}
	result, err := s.engine.Intake(ctx, env)
	return result.Escalation, result.Created, apiError(err)
}

func (s service) Get(ctx context.Context, id string) (types.Escalation, error) {
	result, err := s.db.GetEscalation(ctx, id)
	return result, apiError(err)
}

func (s service) Reply(ctx context.Context, id string, req api.ReplyRequest) error {
	err := s.engine.Reply(ctx, id, req.Body, req.Version)
	switch {
	case errors.Is(err, driver.ErrDeskConflict):
		return fmt.Errorf("%w: %w", api.ErrConflict, err)
	case errors.Is(err, types.ErrRejected):
		return fmt.Errorf("%w: %w", api.ErrInvalid, err)
	default:
		return apiError(err)
	}
}

func (s service) Withdraw(ctx context.Context, id, reason string) error {
	_, err := s.engine.WithdrawWithReason(ctx, id, reason)
	return apiError(err)
}

func (s service) Decide(ctx context.Context, req api.DecideRequest) (api.DecideResult, error) {
	// Bound the date arithmetic before the store computes a calendar expiry.
	if req.RememberDays > 366*(9999-s.clock.Now().UTC().Year()+1) {
		return api.DecideResult{}, fmt.Errorf("%w: remember expiry is out of range", api.ErrInvalid)
	}
	if rem := req.Remember; rem != "" && rem != types.RememberAuto {
		if err := policy.ValidatePrecedentWrite(rem, "", req.Text, req.AllowOneTime); err != nil {
			return api.DecideResult{}, fmt.Errorf("%w: %w", api.ErrInvalid, err)
		}
	}
	result, err := s.engine.Resolve(ctx, req.ID, store.Resolution{
		DeliveryID: req.DeliveryID, Token: req.Token, Choice: req.Choice, Text: req.Text, By: req.By,
		Remember: req.Remember, RememberDays: req.RememberDays, AllowOneTime: req.AllowOneTime,
	})
	if err == nil {
		return api.DecideResult{Escalation: &result}, nil
	}
	if s.home == nil || (!errors.Is(err, store.ErrInvalidToken) && !errors.Is(err, store.ErrNotFound)) {
		return api.DecideResult{}, apiError(err)
	}
	message, err := s.home.Resolve(ctx, s.relay, req.ID, req.Token, types.PendingAnswer{
		DeliveryID: req.DeliveryID, Choice: req.Choice, Text: req.Text, By: req.By,
		Remember: req.Remember, RememberDays: req.RememberDays, AllowOneTime: req.AllowOneTime,
	})
	return api.DecideResult{Message: message}, apiError(err)
}

func (s service) ResolvePeerAnswer(ctx context.Context, home string, answer types.PendingAnswer) error {
	channel, ok := s.cfg.Channels[answer.Surface]
	if !ok || isLocal(channel, s.node) || channel.Home != home || answer.OwnerNode != s.node ||
		answer.RememberDays > 366*(9999-s.clock.Now().UTC().Year()+1) {
		return types.ErrPermanent
	}
	tr, err := s.db.ResolvePeerAnswer(ctx, answer)
	if errors.Is(err, store.ErrInvalidToken) || errors.Is(err, policy.ErrPrecedentSecret) || errors.Is(err, policy.ErrPrecedentOneTime) || errors.Is(err, store.ErrAnswerAttribution) {
		return types.ErrPermanent
	}
	if err == nil && tr.Precedent != nil {
		s.engine.NotifyPrecedent(*tr.Precedent)
	}
	return err
}

func (s service) ListRules(ctx context.Context) ([]types.Precedent, error) {
	return s.db.ListPrecedents(ctx, "")
}

func (s service) AddRule(ctx context.Context, req api.AddRuleRequest) (types.Precedent, error) {
	if err := s.validateProject(req.Project); err != nil {
		return types.Precedent{}, err
	}
	status := req.Status
	switch status {
	case "", "in_force":
		status = "in_force"
	case "conditional":
		if strings.TrimSpace(req.Condition) == "" {
			return types.Precedent{}, fmt.Errorf("%w: conditional precedent requires non-empty condition", api.ErrInvalid)
		}
	default:
		return types.Precedent{}, fmt.Errorf("%w: unsupported precedent status %q (use in_force or conditional)", api.ErrInvalid, status)
	}
	if err := policy.ValidatePrecedentWrite(req.RuleText, req.Question, req.Words, req.AllowOneTime, req.Condition); err != nil {
		return types.Precedent{}, fmt.Errorf("%w: %w", api.ErrInvalid, err)
	}
	now := s.clock.Now().UTC()
	rule := types.Precedent{
		ID: types.NewEscalationID(s.node, now), Project: req.Project, Classes: req.Classes,
		RuleText: req.RuleText, Question: req.Question, Words: req.Words,
		Status: status, Condition: req.Condition,
		CreatedBy: req.CreatedBy, CreatedAt: now, ExpiresAt: req.ExpiresAt, Active: true,
	}
	if err := s.db.AddPrecedent(ctx, rule); err != nil {
		return rule, err
	}
	s.engine.NotifyPrecedent(rule)
	return rule, nil
}

func (s service) ExpireRule(ctx context.Context, id string) error {
	return apiError(s.db.ExpirePrecedent(ctx, id))
}

func (s service) Report(ctx context.Context, day time.Time) (api.Report, error) {
	result, err := s.db.Report(ctx, day)
	return api.Report(result), err
}

func (s service) Status(ctx context.Context) (types.PeerStatus, error) {
	return s.db.Status(ctx)
}

func (s service) SetMode(ctx context.Context, project, mode string) error {
	if err := s.validateProject(project); err != nil {
		return err
	}
	return s.db.SetKV(ctx, "mode:"+project, mode)
}

func (s service) RetryCallback(ctx context.Context, id string) error {
	return apiError(s.db.RetryCallback(ctx, id))
}

func (s service) DropCallback(ctx context.Context, id string) error {
	return apiError(s.db.DropCallback(ctx, id))
}

func (s service) validateProject(project string) error {
	if _, ok := s.cfg.Projects[project]; !ok && project != "default" {
		return fmt.Errorf("%w: %w: %q", api.ErrInvalid, engine.ErrUnknownProject, project)
	}
	return nil
}

func apiError(err error) error {
	var closed *store.AlreadyClosedError
	switch {
	case errors.Is(err, store.ErrInvalidToken):
		return api.ErrForbidden
	case errors.Is(err, store.ErrIdempotencyConflict):
		return api.ErrIdempotencyConflict
	case errors.Is(err, store.ErrNotFound):
		return api.ErrNotFound
	case errors.Is(err, engine.ErrUnknownProject), errors.Is(err, policy.ErrPrecedentSecret), errors.Is(err, policy.ErrPrecedentOneTime), errors.Is(err, store.ErrAnswerAttribution):
		return fmt.Errorf("%w: %w", api.ErrInvalid, err)
	case errors.As(err, &closed):
		return fmt.Errorf("%w: %w", api.ErrConflict, err)
	default:
		return err
	}
}

var _ api.Service = service{}
