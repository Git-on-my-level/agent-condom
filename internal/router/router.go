// Package router selects channels and dispatches driver operations for an owner
// that manages escalation lifecycle and retries.
package router

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

// MatchRoute returns the first matching rule. A nil chain indicates no match.
func MatchRoute(rules []config.Route, envelope types.Envelope, urgency types.Urgency) (chain []string, skipJudge bool) {
	if rule := match(rules, envelope, urgency, false); rule != nil {
		return slices.Clone(rule.Chain), rule.Judge != nil && !*rule.Judge
	}
	return nil, false
}

type AdmissionStore interface {
	// ActiveHandle returns a delivered handle for an active escalation
	// matching channel and subjectKey, or the empty string if none matches.
	ActiveHandle(ctx context.Context, channel, subjectKey string) (string, error)
	// SentSince counts sends on this driving node in the rolling window.
	// History must retain sends after resolution or withdrawal. Include
	// ambiguous attempts conservatively and exclude the current delivery.
	SentSince(ctx context.Context, channel string, since time.Time, excludeDeliveryID string) (int, error)
}

type Router struct {
	node      string
	cfg       *config.Config
	drivers   map[string]types.Driver
	local     LocalStore
	clock     types.Clock
	mu        sync.Mutex
	pollAfter map[string]time.Time
	syncAfter map[string]time.Time
}

func (r *Router) activeHandle(ctx context.Context, envelope types.Envelope, channel string, ch config.ChannelConfig, d types.Driver) (string, error) {
	key := subjectKey(envelope)
	// An ANX ask cannot accept a second question.
	if key == "" || ch.Driver == "anx" {
		return "", nil
	}
	handle, err := r.local.ActiveHandle(ctx, channel, key)
	if err != nil || handle == "" {
		return handle, err
	}
	out, err := d.Poll(ctx, types.PollRequest{Handles: []string{handle}, Options: ch.Options})
	if err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("poll active handle: %w", ctx.Err())
		}
		// The store still has an active handle. A failed optional poll does
		// not justify creating a duplicate.
		return handle, nil
	}
	state := out.Results[handle].State
	if state == types.PollDismissed || state == types.PollAnswered {
		return "", nil
	}
	return handle, nil
}

func subjectKey(env types.Envelope) string {
	if env.Subject != nil {
		return env.Subject.Key
	}
	return ""
}
