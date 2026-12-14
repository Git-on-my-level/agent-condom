package policy

import (
	"regexp"
	"slices"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const humanAction = "human_action"

// Match named subjects and delegations such as "David should sign" or
// "have Nik post". The class must already have been assigned by policy.
const personName = `(?:(?i:David|Nik)|\p{Lu}[\p{L}\p{M}'’-]+)(?:[ /-]\p{Lu}[\p{L}\p{M}'’-]+)*`

var thirdPersonAction = regexp.MustCompile(
	`(?:^|[^\p{L}\p{M}\p{N}_])` + personName + `[\s*_~\x60]+(?i:should|must|needs? to)\b` +
		`|\b(?i:have|ask|tell)\s+[*_~\x60]*` + personName + `[\s*_~\x60]+\p{Ll}`,
)

// GuardHumanActionDraft keeps the proposed text in the judgment receipt.
func GuardHumanActionDraft(e types.Envelope, j *types.Judged, p0 bool) bool {
	if j.Outcome != types.OutcomeAutoAnswer || !slices.Contains(j.Classes, humanAction) ||
		!thirdPersonAction.MatchString(j.Decision) {
		return false
	}
	j.Outcome = types.OutcomeBounce
	if p0 || e.EffectiveKind() != types.DefaultKind || len(j.Classes) > 1 {
		j.Outcome = types.OutcomeEscalate
	}
	j.Guard = types.GuardThirdPersonHumanAction
	return true
}
