package policy

import (
	"slices"
	"strings"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

// Normalize turns an optional judge decision into the final judgment. The
// judge decides unless an independent human approval is required. A route
// that skips judging escalates, a P0 never bounces, a bounce must name missing
// information on a non-P0 decision, an auto-answer never covers work the judge
// says no agent can execute, and invalid or absent output takes the final
// fallback. Class hints from Analyze never override a valid judge decision.
func Normalize(e types.Envelope, raw *types.JudgeOutput, a Analysis, finalFallback types.Outcome, routeSkipJudge bool) types.Judged {
	if e.ApprovalRequirement != "" {
		return types.Judged{
			Outcome: types.OutcomeEscalate, Urgency: types.UrgencyBlocking,
			Classes: sortedClasses(a.Classes), Topic: defaultTopic(e),
			Source: types.SourceRules, Guard: "independent human approval required",
		}
	}
	if routeSkipJudge {
		// Ignore any raw decision supplied by a replay for this route.
		return types.Judged{
			Outcome: types.OutcomeEscalate, Urgency: types.UrgencyBlocking,
			Classes: sortedClasses(a.Classes), Topic: defaultTopic(e),
			Source: types.SourceRules, Guard: "route skips judging",
		}
	}
	j := types.Judged{Source: types.SourceRules, Urgency: types.UrgencyAsync}
	p0 := a.P0 || e.P0
	judged := raw != nil && validOutcome(raw.Outcome)
	if judged {
		j.Source = types.SourceJudge
		j.JudgeOutcome = raw.Outcome
		j.CannotExecute = raw.CannotExecute || raw.Outcome == types.OutcomeChore
		if raw.Outcome == types.OutcomeEscalate && !p0 && !raw.BlockingNow && e.EffectiveKind() == types.DefaultKind {
			j.DuplicateOf = strings.TrimSpace(raw.DuplicateOf)
		}
		j.Outcome = raw.Outcome
		j.Missing = mergeMissing(nil, raw.Missing)
		j.Decision = shorten(strings.TrimSpace(raw.Decision), 1500)
		j.Recommendation = shorten(strings.TrimSpace(raw.Recommendation), 600)
		if raw.Outcome == types.OutcomeEscalate || raw.Outcome == types.OutcomeChore {
			j.Options = normalizeOptions(raw.Options)
		}
		j.Reasoning = shorten(strings.TrimSpace(raw.Reasoning), 900)
		j.Topic = shorten(strings.Join(strings.Fields(raw.Topic), " "), 60)
		var classes, removed []string
		for _, class := range raw.Classes {
			if a.policy.enabled[class] {
				classes = append(classes, class)
			}
		}
		// Removals are kept on the receipt for calibration only.
		for _, r := range raw.ClassesRemoved {
			name := strings.TrimSpace(r.Class)
			if slices.Contains(a.Classes, name) && strings.TrimSpace(r.Evidence) != "" {
				removed = append(removed, name)
			}
		}
		j.Classes = sortedClasses(classes)
		j.ClassesRemoved = sortedClasses(removed)
	} else {
		j.Classes = sortedClasses(a.Classes)
	}
	if j.Topic == "" {
		j.Topic = defaultTopic(e)
	}
	if p0 || (judged && raw.BlockingNow) || (!judged && a.DeadlineSoon && a.DefaultHolds) {
		j.Urgency = types.UrgencyBlocking
	}
	if judged && raw.Outcome == types.OutcomeAutoAnswer &&
		(raw.CannotExecute || slices.ContainsFunc(j.Classes, func(c string) bool { return a.policy.cannotExecute[c] })) {
		// The judge contradicts itself: it answered for an agent that it says
		// cannot act. Only its own output counts here, never a class hint.
		j.CannotExecute = true
		j.Decision = ""
		j.Options = normalizeOptions(raw.Options)
		j.Outcome, j.Guard = types.OutcomeChore, "auto_answer on an action no agent can execute"
		if j.Urgency == types.UrgencyBlocking || e.EffectiveKind() != types.DefaultKind {
			j.Outcome = types.OutcomeEscalate
		}
		return j
	}
	canBounce := e.EffectiveKind() == types.DefaultKind && !p0
	switch {
	case !judged && !p0 && finalFallback == types.OutcomeHold:
		// Hold is a local fallback only. A model cannot request it.
		j.Outcome, j.Guard = types.OutcomeHold, "judge unavailable"
	case !judged:
		j.Outcome = finalFallback
		if !validOutcome(j.Outcome) || p0 || len(j.Classes) > 0 ||
			j.Outcome == types.OutcomeBounce && !canBounce {
			// Without a judge, fail closed on P0 and on any class hint.
			j.Outcome = types.OutcomeEscalate
		}
		j.Guard = "judge fallback"
	case j.Outcome == types.OutcomeChore && (p0 || raw.BlockingNow || e.EffectiveKind() != types.DefaultKind):
		j.Outcome = types.OutcomeEscalate
		j.Guard = "urgent or gated request cannot be batched"
	case j.Outcome == types.OutcomeBounce && p0:
		j.Outcome = types.OutcomeEscalate
		j.Guard = "P0 request needs human review of missing information"
	case j.Outcome == types.OutcomeBounce && (!canBounce || len(j.Missing) == 0):
		j.Outcome = types.OutcomeEscalate
		j.Guard = "bounce requires missing information on a non-P0 decision"
	}
	if j.Outcome == types.OutcomeAutoAnswer && j.Decision == "" {
		j.Decision = "Proceed with the reversible option."
		if e.Default != "" {
			j.Decision = shorten(j.Decision+" Stated default: "+e.Default, 1500)
		}
	}
	return j
}

func validOutcome(outcome types.Outcome) bool {
	return outcome == types.OutcomeChore || outcome == types.OutcomeAutoAnswer || outcome == types.OutcomeBounce || outcome == types.OutcomeEscalate
}

func sortedClasses(classes []string) []string {
	classes = slices.Clone(classes)
	slices.Sort(classes)
	return slices.Compact(classes)
}

func mergeMissing(floor, extra []string) []string {
	missing := slices.Clone(floor)
	for _, message := range extra {
		message = shorten(strings.TrimSpace(message), 200)
		if message != "" && !slices.ContainsFunc(missing, func(old string) bool { return strings.EqualFold(old, message) }) {
			missing = append(missing, message)
		}
	}
	return missing
}

func defaultTopic(e types.Envelope) string {
	words := strings.Fields(e.Question)
	if len(words) > 7 {
		words = words[:7]
	}
	if len(words) == 0 {
		return "Decision"
	}
	return shorten(strings.Join(words, " "), 60)
}

func normalizeOptions(raw []types.DecisionOption) []types.DecisionOption {
	if len(raw) == 0 {
		return nil
	}
	var out []types.DecisionOption
	seenLabels := map[string]bool{}
	seenIDs := map[string]bool{}
	hasRecommended := false
	for _, item := range raw {
		label := shorten(strings.Join(strings.Fields(item.Label), " "), 100)
		if label == "" || strings.EqualFold(label, "hold pending answer") {
			continue
		}
		val := shorten(strings.Join(strings.Fields(item.Value), " "), 120)
		if val == "" {
			val = label
		}
		lk, vk := strings.ToLower(label), strings.ToLower(val)
		if seenLabels[lk] || seenLabels[vk] {
			continue
		}
		seenLabels[lk], seenLabels[vk] = true, true
		id := shorten(strings.TrimSpace(item.ID), 40)
		if id != "" {
			if seenIDs[strings.ToLower(id)] {
				id = ""
			} else {
				seenIDs[strings.ToLower(id)] = true
			}
		}
		recommended := item.Recommended && !hasRecommended
		if recommended {
			hasRecommended = true
		}
		out = append(out, types.DecisionOption{
			ID:            id,
			Label:         label,
			Value:         val,
			Recommended:   recommended,
			Consequence:   shorten(strings.Join(strings.Fields(item.Consequence), " "), 240),
			Reversibility: shorten(strings.Join(strings.Fields(item.Reversibility), " "), 40),
		})
		if len(out) >= 6 {
			break
		}
	}
	return out
}

func shorten(value string, limit int) string {
	for i := range value {
		if limit == 0 {
			return value[:i]
		}
		limit--
	}
	return value
}
