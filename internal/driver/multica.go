package driver

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

var (
	issueURL = regexp.MustCompile(`^https://[^/?#]+/(?:[^/?#]+/)*issues?/([^/?#]+)(?:[/?#].*)?$`)
	issueID  = regexp.MustCompile(`^(?:[A-Za-z][A-Za-z0-9]*-[1-9][0-9]*|[0-9a-fA-F]{8}-(?:[0-9a-fA-F]{4}-){3}[0-9a-fA-F]{12})$`)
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
	if e.Closed.State == types.ClosedBounced {
		body = prefix + "Returned to owner without authorization.\\n\\n" + answer
	}
	key := cmp.Or(e.Closed.DeliveryID, payload.CallbackID)
	_, err = cmd.run(ctx, strings.NewReader(body), "issue", "comment", "add", id, "--content-stdin", "--idempotency-key", key)
	return err
}
