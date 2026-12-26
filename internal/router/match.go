package router

import (
	"slices"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

// BypassRoute finds a judge-disabled route before a judge supplies urgency.
// Such a rule always tests its urgency predicate against blocking.
func BypassRoute(rules []config.Route, envelope types.Envelope) *config.Route {
	urgency := types.UrgencyAsync
	if envelope.P0 {
		urgency = types.UrgencyBlocking
	}
	route := match(rules, envelope, urgency, true)
	if route != nil && route.Judge != nil && !*route.Judge {
		return route
	}
	return nil
}

func match(rules []config.Route, envelope types.Envelope, urgency types.Urgency, preliminary bool) *config.Route {
	for _, route := range rules {
		if route.Kind != "" && route.Kind != envelope.EffectiveKind() ||
			route.P0 != nil && *route.P0 != envelope.P0 {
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

// EscalationChain selects the same policy route for live processing and replay.
func EscalationChain(rules []config.Route, envelope types.Envelope, judged types.Judged) []string {
	if judged.Outcome != types.OutcomeEscalate {
		return nil
	}
	if route := BypassRoute(rules, envelope); route != nil {
		return slices.Clone(route.Chain)
	}
	chain, _ := MatchRoute(rules, envelope, judged.Urgency)
	return chain
}
