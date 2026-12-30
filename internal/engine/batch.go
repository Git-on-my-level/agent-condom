package engine

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

// Treat a match as a subscription, never as authority to resolve the new request.
func (e *Engine) prepareBatch(ctx context.Context, item types.Escalation, j *types.Judged) error {
	p := e.opts.Config.Projects[item.Project]
	eligible := item.Envelope.EffectiveKind() == types.DefaultKind && item.Envelope.ApprovalRequirement == "" && !item.Envelope.P0 && j.Urgency != types.UrgencyBlocking
	if j.Outcome == types.OutcomeChore && (!eligible || !p.BatchChores) {
		j.Outcome = types.OutcomeEscalate
		j.Guard = "batching unavailable"
	}
	id := j.DuplicateOf
	j.DuplicateOf = ""
	if !eligible || !p.SubscribeDuplicates || id == "" || id == item.ID || j.Outcome != types.OutcomeEscalate || item.Mode != config.ModeLive {
		return nil
	}
	root, err := e.db.GetEscalation(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if root.Project != item.Project || root.Mode != config.ModeLive || root.Envelope.EffectiveKind() != types.DefaultKind || root.Envelope.ApprovalRequirement != "" || root.Judged == nil || root.Judged.DuplicateOf != "" || root.Judged.Outcome != types.OutcomeEscalate {
		return nil
	}
	if root.Closed != nil && (root.Closed.State != types.ClosedResolved || root.Closed.ClosedAt.Before(e.opts.Clock.Now().Add(-30*24*time.Hour))) {
		return nil
	}
	j.DuplicateOf = id
	return nil
}

// Re-read the durable root on every pass, including after a worker restart.
// A withdrawn or unanswered original sends the subscriber through its own route.
func (e *Engine) followDecision(ctx context.Context, item types.Escalation, id string) error {
	root, err := e.db.GetEscalation(ctx, id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil && e.opts.Config.Projects[item.Project].SubscribeDuplicates {
		if root.Closed == nil {
			return nil
		}
		if root.Closed.State == types.ClosedResolved {
			_, err = e.close(ctx, item.ID, types.ClosedInfo{State: types.ClosedDuplicate, Reason: "Original decision recorded on " + id + ". No separate approval granted."})
			return err
		}
	}
	if err := e.db.ReleaseSubscription(ctx, item.ID); err != nil {
		return err
	}
	item.Judged.DuplicateOf = ""
	return e.route(ctx, item, e.escalationChain(item.Envelope, *item.Judged), "")
}
