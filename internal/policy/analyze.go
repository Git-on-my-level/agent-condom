package policy

import (
	"slices"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

// Analysis is advisory evidence supplied to the judge. Only P0 and the
// deadline/default signals feed deterministic physics; Classes are hints
// that bind nothing unless the judge itself is unavailable.
type Analysis struct {
	// Classes lists enabled classes the request claimed or a configured
	// detector hinted at. The judge decides; these never override it.
	Classes []string `json:"classes"`
	// Missing is retained for prompt-template compatibility and is always
	// empty: prerequisites are advisory text in each class's requirements.
	Missing      []string `json:"missing"`
	BlockingSure bool     `json:"blocking_sure"`
	DeadlineSoon bool     `json:"deadline_soon"`
	DefaultHolds bool     `json:"default_holds"`
	P0           bool     `json:"p0"`

	policy Policy
}

// prerequisite is deprecated advisory metadata: its message is shown to the
// judge as a class requirement. Its regexes are compiled only so existing
// configs keep validating; they are never enforced.
type prerequisite struct {
	message string
}

func compilePrerequisite(name string, rule config.PrereqConfig) (prerequisite, error) {
	p := prerequisite{message: rule.Message}
	if p.message == "" {
		p.message = name
	}
	if _, err := optionalRegex(rule.TextRegex); err != nil {
		return p, err
	}
	return p, nil
}

// Analyze collects advisory class hints and the P0 and deadline signals.
func Analyze(e types.Envelope, p Policy, now time.Time) Analysis {
	text := envelopeText(e)
	p0 := e.P0 || matches(p.p0, text)
	decision := e.EffectiveKind() == types.DefaultKind
	sure := p0 || slices.Contains(p.blockingKinds, e.EffectiveKind())
	a := Analysis{
		Classes:      []string{},
		Missing:      []string{},
		P0:           p0,
		BlockingSure: sure,
		DeadlineSoon: sure || e.Deadline != nil && e.Deadline.Sub(now) <= p.window,
		DefaultHolds: decision && matches(p.hold, e.Default),
		policy:       p,
	}
	for _, class := range p.classes {
		hinted := slices.Contains(e.ClassesClaimed, class.Name)
		for _, d := range class.detectors {
			hinted = hinted || d.matches(e, text)
		}
		if hinted {
			a.Classes = append(a.Classes, class.Name)
		}
	}
	return a
}

func envelopeText(e types.Envelope) string {
	parts := []string{e.Question, e.Default, e.Recommendation}
	for _, item := range e.Items {
		parts = append(parts, item.Label, item.Detail, item.Consequence)
	}
	return strings.Join(parts, " ")
}
