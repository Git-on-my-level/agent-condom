package policy

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var (
	// ErrPrecedentSecret is returned when a precedent appears to contain secrets or PII.
	ErrPrecedentSecret = errors.New("precedent refused: looks like a secret or sensitive identifier")
	// ErrPrecedentOneTime is returned when a precedent looks like a one-time tactical approval.
	ErrPrecedentOneTime = errors.New("precedent refused: one-time tactical approval does not belong in standing precedents; pass --allow-one-time to override")
)

type namedPattern struct {
	name string
	re   *regexp.Regexp
}

var (
	pointerPatterns = []*regexp.Regexp{
		regexp.MustCompile(`https?://\S+`),
		regexp.MustCompile(`(?:/Users|/home|~)/\S+`),
		regexp.MustCompile(`\b[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\b`),
		regexp.MustCompile(`\b(?:msg|session|uuid|ordinal)[=: ]\S+`),
	}
	numericSecretPatterns = []namedPattern{
		{"ssn", regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`)},
		{"card number", regexp.MustCompile(`\b(?:\d[ -]?){15,16}\b`)},
	}
	strictSecretPatterns = []namedPattern{
		{"private key", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`)},
		{"aws key", regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)},
		{"api token", regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{20,}|ghp_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,}|xox[abpr]-[A-Za-z0-9-]{10,}|anxd_[A-Za-z0-9_-]{16,}|sc_[A-Za-z0-9_-]{16,})\b`)},
		{"credential assignment", regexp.MustCompile(`(?i)\b(?:password|passwd|secret|api[_-]?key|token)\s*[:=]\s*\S{6,}`)},
		{"url credentials", regexp.MustCompile(`://[^/\s@:]+:[^/\s@]+@`)},
	}
	recommendedPrefix = regexp.MustCompile(`(?i)^\(recommended\)\s*`)
	recommendedSuffix = regexp.MustCompile(`(?i)\s*\(recommended\)[.!?]*$`)
	oneTimeCmdRe      = regexp.MustCompile(`(?i)^(?:(?:yes|yep|yeah|ya|ok|okay|sure|approved?)[,!\s]+)?(?:(?:land|merge|rebase|cherry-pick)\s+(?:it|them|both|this|that|as\s+is|now|here|when\s+(?:green|clean|ready)|at\s+head|at\s+landing|(?:the\s+)?(?:pair|set|stack|batch|group|pr|pull\s+request|branch|worktree)|all(?:\s+(?:of\s+(?:it|them)|two|three|four|five|\d+))?|(?:pr|pull\s+request)\s*#?\d+|#\d{3,}|this\s+(?:pr|pull\s+request|branch|worktree|stack|batch|pair))(?:\s+(?:now|as\s+is|when\s+(?:green|clean|ready)|after\s+(?:the\s+)?(?:tests?|fixes?|review|ci)))?|(?:ship|deploy|delete|purge|force-remove)\s+(?:it|them|this|that|now|all(?:\s+\w+)?|(?:this|the)\s+(?:pr|issue|branch|worktree|migration|transition|worker)|worktree\s+\S+|branch\s+\S+)(?:\s+now)?|(?:close|drop|archive|remove)\s+(?:(?:this|the)\s+(?:pr|issue|worktree|branch)|(?:pr|issue)\s*#?\d+|#\d{3,}|worktree\s+\S+|branch\s+\S+)(?:\s+now)?|(?:run|apply)\s+(?:this|the)\s+(?:one\s+)?(?:db\s+|database\s+)?(?:migration|transition)(?:\s+now)?)[.!]?$`)
	shortAssentRe     = regexp.MustCompile(`(?i)^(?:yes|yep|yeah|ya|ok|okay|sure|approve|approved|go\s+ahead|go\s+for\s+it|do\s+it|yes,?\s+do\s+it|ship\s+it|sgtm|lgtm|delete\s+now|close\s+it|drop\s+it|archive\s+it)[\s.!?,]*$`)
	oneOffExecQRe     = regexp.MustCompile(`(?i)\b(?:(?:merge|land|rebase)\s+(?:pr\b|pull\s+request|#\d+|it\b|them\b)|(?:delete|remove|drop|archive|clean\s+up)\s+(?:(?:this|the|scratch|stale)\s+)?(?:worktree|branch|issue|pr|file|log)s?|(?:run|apply)\s+(?:this|the)\s+(?:one\s+)?(?:db\s+|database\s+)?(?:migration|transition)|deploy\s+(?:the\s+[\w-]+\s+)?(?:worker|now|this|it)|close\s+(?:#\d+|(?:this|the)\s+(?:pr|issue)|it\s+without\s+merging))\b`)
)

// ScanPrecedentSecrets returns the names of any secret/PII patterns matched.
// High-confidence token/key/URL-userinfo patterns run on raw text; pointer
// stripping applies only before noisy numeric patterns (SSN, card numbers).
func ScanPrecedentSecrets(texts ...string) []string {
	raw := strings.Join(texts, "\n")
	stripped := raw
	for _, re := range pointerPatterns {
		stripped = re.ReplaceAllString(stripped, " ")
	}
	var hits []string
	for _, p := range strictSecretPatterns {
		if p.re.MatchString(raw) {
			hits = append(hits, p.name)
		}
	}
	for _, p := range numericSecretPatterns {
		if p.re.MatchString(stripped) {
			hits = append(hits, p.name)
		}
	}
	return hits
}

// LooksLikeOneTimeApproval reports whether text looks like a single-action
// tactical approval rather than a durable standing precedent.
func LooksLikeOneTimeApproval(text, question string) bool {
	w := normSpace(text)
	w = recommendedPrefix.ReplaceAllString(w, "")
	w = recommendedSuffix.ReplaceAllString(w, "")
	w = strings.TrimSpace(w)
	if w == "" {
		return false
	}
	if oneTimeCmdRe.MatchString(w) {
		return true
	}
	q := normSpace(question)
	if q != "" && shortAssentRe.MatchString(w) && oneOffExecQRe.MatchString(q) {
		return true
	}
	return false
}

// ValidatePrecedentWrite enforces write-time safety on standing precedents:
// secrets are always refused, and one-time tactical approvals are refused
// unless allowOneTime is true.
func ValidatePrecedentWrite(ruleText, question, words string, allowOneTime bool, extra ...string) error {
	all := append([]string{ruleText, question, words}, extra...)
	if hits := ScanPrecedentSecrets(all...); len(hits) > 0 {
		return fmt.Errorf("%w (%s)", ErrPrecedentSecret, strings.Join(hits, ", "))
	}
	if !allowOneTime && LooksLikeOneTimeApproval(ruleText, question) {
		return ErrPrecedentOneTime
	}
	return nil
}

func normSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
