package driver

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

var (
	mergeGate = regexp.MustCompile(`(?i)^(?:(?:approve|should (?:we|i)|can (?:we|i))[: ]+)?(?:pre-)?merge\b`)
	prKey     = regexp.MustCompile(`^github:pr:([a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+)#([1-9][0-9]*)$`)
	prURL     = regexp.MustCompile(`^https://github\.com/([a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+)/pull/([1-9][0-9]*)/?(?:[?#].*)?$`)
	issueURL  = regexp.MustCompile(`^https://[^/?#]+/(?:[^/?#]+/)*issues?/([^/?#]+)(?:[/?#].*)?$`)
	issueID   = regexp.MustCompile(`^(?:[A-Za-z][A-Za-z0-9]*-[1-9][0-9]*|[0-9a-fA-F]{8}-(?:[0-9a-fA-F]{4}-){3}[0-9a-fA-F]{12})$`)
)

func HasMulticaIssue(e types.Envelope) bool { return multicaID(e) != "" }

// Only Multica-scoped references name a Multica issue: a generic subject key,
// issue ID or URL may belong to another tracker with a colliding identifier.
func multicaID(e types.Envelope) string {
	id := cmp.Or(option(e.Evidence, "multica_issue_id"), option(e.Evidence, "multica_issue"))
	if key, ok := strings.CutPrefix(externalKey(e), "multica:"); ok {
		id = key
	} else if e.Subject != nil {
		if key, ok := strings.CutPrefix(e.Subject.Key, "multica:"); ok {
			id = cmp.Or(id, key)
		}
	}
	if id != "" {
		if issueID.MatchString(id) {
			return id
		}
		return ""
	}
	if m := issueURL.FindStringSubmatch(option(e.Evidence, "multica_issue_url")); m != nil && issueID.MatchString(m[1]) {
		return m[1]
	}
	return ""
}

func canonicalPR(match []string) string {
	if match == nil {
		return ""
	}
	return "https://github.com/" + match[1] + "/pull/" + match[2]
}

// A review link can be supporting evidence for an unrelated decision. Only
// infer a PR from links for an unambiguous merge gate.
func linkedPR(e types.Envelope) string {
	if url := canonicalPR(prKey.FindStringSubmatch(externalKey(e))); url != "" {
		return url
	}
	if e.Subject != nil && prURL.MatchString(e.Subject.URL) {
		return canonicalPR(prURL.FindStringSubmatch(e.Subject.URL))
	}
	if url := canonicalPR(prURL.FindStringSubmatch(option(e.Evidence, "pr_url"))); url != "" {
		return url
	}
	b := briefFor(e, types.Judged{})
	if !mergeGate.MatchString(b.title) {
		return ""
	}
	var target string
	for _, link := range b.links {
		if url := canonicalPR(prURL.FindStringSubmatch(link.URL)); url != "" {
			if target != "" && target != url {
				return ""
			}
			target = url
		}
	}
	return target
}

type multicaIssue struct {
	ID           string
	Identifier   string
	Status       string
	Category     string `json:"status_category"`
	AssigneeType string `json:"assignee_type"`
	AssigneeID   string `json:"assignee_id"`
}

func readIssue(ctx context.Context, cmd command, id string) (multicaIssue, error) {
	var issue multicaIssue
	body, err := cmd.run(ctx, nil, "issue", "get", id, "--output", "json")
	if err != nil || json.Unmarshal(body, &issue) != nil || (issue.ID != id && issue.Identifier != id) {
		return issue, fmt.Errorf("cannot verify Multica issue %s", id)
	}
	return issue, nil
}

func (d *ANXDriver) closureEvidence(ctx context.Context, e types.Envelope) (string, error) {
	var readErr error
	if url := linkedPR(e); url != "" {
		gh := newCommand([]string{"gh"}, d.cmd.runner, 10*time.Second)
		body, err := gh.run(ctx, nil, "pr", "view", url, "--json", "state,url")
		var pr struct{ State, URL string }
		if err != nil || json.Unmarshal(body, &pr) != nil || !strings.EqualFold(pr.URL, url) {
			readErr = fmt.Errorf("cannot verify PR %s", url)
		} else if pr.State == "MERGED" || pr.State == "CLOSED" {
			return pr.URL + " was " + strings.ToLower(pr.State) + ".", nil
		}
	}
	if id := multicaID(e); id != "" {
		issue, err := readIssue(ctx, newCommand([]string{"multica"}, d.cmd.runner, 10*time.Second), id)
		if err != nil {
			return "", errors.Join(readErr, err)
		}
		for _, state := range []string{issue.Status, issue.Category} {
			switch state {
			case "done", "completed", "closed", "resolved", "decided", "canceled", "cancelled":
				return "Multica " + id + " is " + state + ".", nil
			}
		}
	}
	return "", readErr
}

// Reconcile checks the exact proposal again before resolving the thread. A
// newer proposal or human decision wins over a stale inbox list.
func (d *ANXDriver) Reconcile(ctx context.Context, delivery types.Delivery, e types.Envelope, listed bool) (types.PollResult, error) {
	evidence, readErr := d.closureEvidence(ctx, e)
	if listed && evidence == "" {
		return types.PollResult{}, readErr
	}
	var out struct {
		Thread struct {
			Ref, Mailbox string
			OpenID       string `json:"open_inbox_item_id"`
		}
		Entries []struct {
			Kind, ID, Status, Details string
			InboxID                   string `json:"inbox_item_id"`
			ProposalID                string `json:"proposal_event_id"`
			Chosen                    string `json:"chosen_text"`
			Actor                     struct{ Kind, Display string }
			Outcome                   string
		}
	}
	if err := d.call(ctx, d.options, &out, "thread", delivery.Handle); err != nil {
		return types.PollResult{}, err
	}
	for _, p := range out.Entries {
		if p.Kind != "proposal" || p.ID != strings.TrimPrefix(delivery.Handle, "event:") || !hasMarker(p.Details, delivery.DeliveryID) {
			continue
		}
		if p.Status == "answered" {
			// An older answer can have fallen off the requester's list.
			for _, entry := range out.Entries {
				if entry.Kind == "decision" && entry.ProposalID == p.ID && entry.Actor.Kind == "human" && entry.Outcome == "answered" && entry.Chosen != "" {
					return types.PollResult{State: types.PollAnswered, Choice: entry.Chosen, Text: entry.Chosen, By: entry.Actor.Display}, nil
				}
			}
			return types.PollResult{}, nil
		}
		if evidence == "" {
			return types.PollResult{}, readErr
		}
		if out.Thread.Mailbox != "done" {
			if p.Status != "open" || p.InboxID == "" || p.InboxID != out.Thread.OpenID || out.Thread.Ref == "" {
				return types.PollResult{}, nil
			}
			if err := d.call(ctx, d.options, nil, "reply", out.Thread.Ref, evidence, "--resolve"); err != nil {
				if errors.Is(err, errANXConflict) {
					log.Printf("acdm: anx reply %q: conflict, settled elsewhere", delivery.DeliveryID)
					return types.PollResult{ExternalClosure: "ANX reply conflict, settled elsewhere"}, nil
				}
				return types.PollResult{}, err
			}
		}
		log.Printf("acdm: settled ANX %q delivery %q: %s", delivery.Handle, delivery.DeliveryID, evidence)
		return types.PollResult{ExternalClosure: evidence}, nil
	}
	return types.PollResult{}, nil
}

// NotifyMultica runs from the transactional callback outbox. Multica dedupes
// the same key even if a process exits after posting but before local commit.
func NotifyMultica(ctx context.Context, payload types.CallbackPayload) error {
	e := payload.Escalation
	id := multicaID(e.Envelope)
	if id == "" {
		return fmt.Errorf("%w: multica callback requires a Multica issue reference", types.ErrPermanent)
	}
	if e.Closed == nil {
		return fmt.Errorf("%w: multica callback requires a closed escalation", types.ErrPermanent)
	}
	cmd := newCommand([]string{"multica"}, nil, 10*time.Second)
	issue, err := readIssue(ctx, cmd, id)
	if err != nil {
		return err
	}
	var prefix string
	if issue.AssigneeType == "agent" && issue.AssigneeID != "" {
		prefix = "[@Owner](mention://agent/" + issue.AssigneeID + ") "
	}
	answer := e.Closed.Text
	if e.Closed.Choice != "" && e.Closed.Choice != answer {
		answer = strings.TrimSpace(e.Closed.Choice + "\n" + answer)
	}
	body := prefix + cmp.Or(e.Closed.By, "The reviewer") + " decided in ANX\n\n" + answer
	key := cmp.Or(e.Closed.DeliveryID, payload.CallbackID)
	_, err = cmd.run(ctx, strings.NewReader(body), "issue", "comment", "add", id, "--content-stdin", "--idempotency-key", key)
	return err
}
