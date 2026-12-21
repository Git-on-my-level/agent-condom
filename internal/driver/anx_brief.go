package driver

import (
	"cmp"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

var (
	mention = regexp.MustCompile(`\[(@[^\]\n]+)\]\(mention://agent/[^)\s]+\)`)
	// "ASK <Name>" directives address any named human; no name is built in.
	askName          = `(?i:ASK)\s+\p{Lu}[\p{L}\p{M}'’-]*`
	defaultDirective = regexp.MustCompile(`^` + askName + `\s*\((?i:default)[^:()]*:\s*([^()]+)\)`)
	directive        = regexp.MustCompile(`^(?:` + askName + `(?:\s*/\s*(?i:HUMAN_GATE))?(?:\s*\([^)]*\))?|(?i:HUMAN_GATE))\s*[:—–-]?\s*`)
	briefField       = regexp.MustCompile(`(?i)^(context|situation|impact|stakes|recommendation|i recommend|why|rationale|alternatives?|if no answer|pr|issue|review links?|ci|review|blast radius)\s*:(.*)$`)
	reviewURL        = regexp.MustCompile(`https?://[^\s<>()\[\]]+`)
)

func compactTitle(s string, limit int) string {
	s = strings.Join(strings.Fields(mention.ReplaceAllString(s, "$1")), " ")
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	prefix := string(r[:limit])
	if i := strings.LastIndexByte(prefix, ' '); i > 0 {
		return prefix[:i] + "…"
	}
	return string(r[:limit-1]) + "…"
}

type anxBrief struct {
	title, situation, impact, why, recommend, fallback, details string
	alternatives                                                []string
	links                                                       []reviewLink
}

func externalKey(e types.Envelope) string {
	var key string
	if e.Subject != nil {
		key = e.Subject.Key
	}
	return cmp.Or(e.SubjectKey, e.ExternalRef, option(e.Evidence, "subject_key"), option(e.Evidence, "external_ref"), key)
}

// Only parse human-facing source fields. Rendered packets also contain private
// callback instructions and answer tokens.
func briefFor(e types.Envelope, j types.Judged) anxBrief {
	ev := e.Evidence
	fields := make(map[string]string)
	b := anxBrief{alternatives: evidenceValues[string](ev, "alternatives"), links: evidenceValues[reviewLink](ev, "review_links")}
	question := strings.TrimSpace(mention.ReplaceAllString(e.Question, "$1"))
	first, _, _ := strings.Cut(question, "\n")
	action := directive.ReplaceAllString(strings.Trim(first, " *>\t"), "")
	b.title = compactTitle(cmp.Or(j.Topic, action, first), 160)
	var prose, details []string
	for i, source := range []string{question, option(ev, "body"), option(ev, "details")} {
		section := ""
		for _, raw := range strings.Split(source, "\n") {
			line := strings.TrimSpace(raw)
			if line == "" {
				continue
			}
			clean := strings.TrimLeft(line, "- *>\t")
			if strings.HasPrefix(strings.ToUpper(clean), "CALLBACK:") {
				section = ""
				continue
			}
			if m := briefField.FindStringSubmatch(strings.ReplaceAll(clean, "**", "")); m != nil {
				section, clean = strings.ToLower(m[1]), strings.TrimSpace(m[2])
			} else if rest, ok := strings.CutPrefix(clean, "I recommend "); ok {
				section, clean = "recommendation", rest
			} else if section == "" {
				if i == 0 {
					prose = append(prose, directive.ReplaceAllString(line, ""))
				} else if i == 2 {
					details = append(details, line)
				}
			}
			switch section {
			case "alternative", "alternatives":
				for _, alt := range strings.Split(clean, ";") {
					b.alternatives = append(b.alternatives, strings.TrimSpace(alt))
				}
			case "pr", "issue", "review link", "review links":
			default:
				if section != "" {
					fields[section] = strings.TrimSpace(fields[section] + " " + clean)
				}
			}
			for _, link := range reviewURL.FindAllString(clean, -1) {
				if section == "pr" || section == "issue" || strings.HasPrefix(section, "review") || strings.HasPrefix(link, "https://github.com/") {
					b.links = append(b.links, reviewLink{Label: "Review", URL: strings.TrimRight(link, ".,;")})
				}
			}
		}
	}
	if e.Subject != nil && e.Subject.URL != "" {
		b.links = append(b.links, reviewLink{Label: "Subject", URL: e.Subject.URL})
	}
	if url := option(ev, "multica_issue_url"); url != "" {
		b.links = append(b.links, reviewLink{Label: "Issue", URL: url})
	}
	if url := cmp.Or(option(ev, "pr_url"), canonicalPR(prKey.FindStringSubmatch(externalKey(e)))); url != "" {
		b.links = append(b.links, reviewLink{Label: "PR", URL: url})
	}
	action = strings.TrimSuffix(compactTitle(cmp.Or(action, b.title), 150), "?")
	b.situation = cmp.Or(option(ev, "situation"), option(ev, "context"), fields["situation"], fields["context"], strings.Join(prose, "\n"), b.title)
	ci := cmp.Or(option(ev, "ci_summary"), option(ev, "ci"), fields["ci"])
	review := cmp.Or(option(ev, "review_summary"), fields["review"])
	b.fallback = cmp.Or(e.Default, option(ev, "if_no_answer"), fields["if no answer"])
	if m := defaultDirective.FindStringSubmatch(first); b.fallback == "" && m != nil {
		b.fallback = strings.TrimSpace(m[1])
	}
	b.impact = cmp.Or(option(ev, "impact"), option(ev, "stakes"), fields["impact"], fields["stakes"], option(ev, "blast_radius"), fields["blast radius"])
	b.recommend = cmp.Or(e.Recommendation, option(ev, "recommendation"), fields["recommendation"], fields["i recommend"], j.Recommendation)
	b.why = cmp.Or(option(ev, "recommendation_why"), option(ev, "why"), fields["why"], fields["rationale"], j.Reasoning, review, ci)
	if guard := j.Override(); guard != "" && j.JudgeOutcome == types.OutcomeAutoAnswer {
		b.why = "Guard " + guard + " requested review of an auto-answer. " + j.Reasoning
		if j.Urgency == types.UrgencyAsync && b.impact == "" {
			b.impact = "The judge found no current blocker. Review was requested by the guard."
		}
	}
	for _, fact := range []string{ci, review} {
		if fact != "" && fact != b.why && !strings.Contains(b.situation, fact) {
			b.situation += "\n" + fact
		}
	}
	gate := e.Kind == "human_gate" || e.Kind == "ui_approval" || mergeGate.MatchString(action) || strings.HasPrefix(strings.ToLower(action), "approve ")
	if b.recommend == "" {
		b.recommend = action
		if gate {
			b.recommend = "Approve: " + action
		}
	}
	if b.impact == "" {
		b.impact = "On hold until you decide: " + action
		if b.fallback != "" {
			b.impact = "Without an answer on “" + action + "”, the stated fallback is “" + b.fallback + "”."
		}
	}
	if b.why == "" {
		b.why = "The requester needs your decision on “" + action + "”."
		if gate {
			b.why = "Approval would unblock “" + action + "”."
		}
	}
	b.details = strings.Join(details, "\n")
	if key := externalKey(e); key != "" {
		// Current CLIs reject --subject-key and --related-ref. Keep the key
		// machine-readable without inventing a card or changing the ask ID.
		meta, _ := json.Marshal(map[string]string{"subject_key": key})
		b.details = strings.TrimSpace(b.details + "\n\nacdm metadata: " + string(meta))
	}
	return b
}
