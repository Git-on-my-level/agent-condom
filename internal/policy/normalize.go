package policy

import (
	"slices"
	"strings"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

// Normalize applies the guard matrix to the deterministic floor and optional
// judge decision. The caller can attach the original JSON and runner metadata
// to the returned receipt.
func Normalize(e types.Envelope, raw *types.JudgeOutput, a Analysis, finalFallback types.Outcome, routeSkipJudge bool) types.Judged {
	if routeSkipJudge {
		// Ignore any raw decision supplied by a replay for this route.
		return types.Judged{
			Outcome: types.OutcomeEscalate, Urgency: types.UrgencyBlocking,
			Classes: sortedClasses(a.Classes), Topic: defaultTopic(e),
			Source: types.SourceRules, Guard: "route skips judging",
		}
	}
	j := types.Judged{Source: types.SourceRules, Urgency: types.UrgencyAsync}
	judged := raw != nil && validOutcome(raw.Outcome)
	// An evidenced judge removal clears a keyword-detected class and releases
	// its prerequisites. Claimed or structurally detected classes, undetected
	// classes, and removals without evidence are ignored.
	removed := map[string]bool{}
	var removedList []string
	if judged {
		for _, r := range raw.ClassesRemoved {
			name := strings.TrimSpace(r.Class)
			if name == "" || removed[name] || !slices.Contains(a.Classes, name) ||
				a.hard[name] || strings.TrimSpace(r.Evidence) == "" {
				continue
			}
			removed[name] = true
			removedList = append(removedList, name)
		}
	}
	classes := slices.Clone(a.Classes)
	var added []string
	if judged {
		j.Source = types.SourceJudge
		j.JudgeOutcome = raw.Outcome
		j.Outcome = raw.Outcome
		j.Missing = mergeMissing(nil, raw.Missing)
		j.Decision = shorten(strings.TrimSpace(raw.Decision), 1500)
		j.Recommendation = shorten(strings.TrimSpace(raw.Recommendation), 600)
		j.Reasoning = shorten(strings.TrimSpace(raw.Reasoning), 900)
		j.Topic = shorten(strings.Join(strings.Fields(raw.Topic), " "), 60)
		for _, class := range raw.Classes {
			if a.policy.enabled[class] && !slices.Contains(classes, class) {
				classes = append(classes, class)
				added = append(added, class)
			}
		}
	}
	j.Classes = sortedClasses(slices.DeleteFunc(classes, func(class string) bool { return removed[class] }))
	j.ClassesRemoved = sortedClasses(removedList)
	p0 := a.P0 || e.P0
	missing := a.Missing
	if !p0 && (len(added) > 0 || len(removed) > 0) {
		// Other kinds keep their floor behavior, but a newly added class
		// always brings its configured prerequisites with it.
		classesToCheck := added
		if checksDetectedPrerequisites(e) {
			classesToCheck = j.Classes
		}
		missing = a.policy.missingPrerequisites(e, envelopeText(e), classesToCheck)
	}
	if j.Topic == "" {
		j.Topic = defaultTopic(e)
	}
	if p0 || (judged && raw.BlockingNow) || (!judged && a.DeadlineSoon && a.DefaultHolds) {
		j.Urgency = types.UrgencyBlocking
	}
	canJudgeBounce := e.EffectiveKind() == types.DefaultKind && !p0
	invalidBounce := j.Outcome == types.OutcomeBounce && (!canJudgeBounce || len(j.Missing) == 0)
	switch {
	case !p0 && len(missing) != 0:
		if j.Outcome != types.OutcomeBounce || j.Decision == "" {
			j.Decision = "Provide the missing information and resubmit."
		}
		j.Outcome = types.OutcomeBounce
		j.Missing = mergeMissing(missing, j.Missing)
		j.Guard = types.GuardMissingPrerequisites
	case GuardHumanActionDraft(e, &j, p0):
		// The draft and policy outcome are already recorded in j.
	case len(j.Classes) > 0:
		if !judged || j.Outcome == types.OutcomeAutoAnswer || invalidBounce {
			j.Outcome = types.OutcomeEscalate
			j.Guard = "reserved class: " + strings.Join(j.Classes, ", ")
		}
	case !judged:
		j.Outcome = finalFallback
		if !validOutcome(j.Outcome) {
			j.Outcome = types.OutcomeEscalate
		}
		if j.Outcome == types.OutcomeBounce && !canJudgeBounce {
			j.Outcome = types.OutcomeEscalate
		}
		j.Guard = "judge fallback"
	case j.Outcome == types.OutcomeEscalate:
		j.Outcome = types.OutcomeAutoAnswer
		j.Guard = "escalation named no reserved class"
	case p0 && j.Outcome == types.OutcomeBounce && len(j.Missing) != 0:
		j.Outcome = types.OutcomeEscalate
		j.Guard = "P0 request needs human review of missing information"
	case invalidBounce:
		j.Outcome = types.OutcomeAutoAnswer
		j.Guard = "bounce requires missing information on a non-P0 decision"
	}
	if j.Outcome == types.OutcomeAutoAnswer && j.Decision == "" {
		j.Decision = "Proceed with the reversible option. No reserved class applies."
		if e.Default != "" {
			j.Decision = shorten(j.Decision+" Stated default: "+e.Default, 1500)
		}
	}
	return j
}

func validOutcome(outcome types.Outcome) bool {
	return outcome == types.OutcomeAutoAnswer || outcome == types.OutcomeBounce || outcome == types.OutcomeEscalate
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

func shorten(value string, limit int) string {
	for i := range value {
		if limit == 0 {
			return value[:i]
		}
		limit--
	}
	return value
}
