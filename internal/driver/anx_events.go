package driver

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func deskResult(a *types.DeskAnswer, follow *types.DeskFollowUp, version, revision int64, expired bool) (types.PollResult, error) {
	p := types.PollResult{State: types.PollOpen, Version: version, ProposalRevision: revision, Expired: expired}
	if a == nil {
		p.PendingFollowUp = follow
		return p, nil
	}
	if a.Assurance < 1 || a.Assurance > 3 || strings.TrimSpace(cmp.Or(a.Text, a.Value, a.OptionID)) == "" && !hasVerdicts(a) {
		return p, types.ErrTransient
	}
	p.State = types.PollAnswered
	p.Choice = cmp.Or(a.Value, a.Text, a.OptionID)
	p.Text = a.Text
	if strings.TrimSpace(p.Choice) == "" {
		// A checklist can be answered by its verdicts alone. Callers that read
		// only the text still need the answer.
		p.Text = "Item verdicts: " + string(a.ItemVerdicts)
	}
	p.By = cmp.Or(a.Human, a.Witness, a.Relayer)
	if a.ProposalRevision == 0 && revision != 0 {
		answer := *a
		answer.ProposalRevision = revision
		a = &answer
	}
	p.Desk = a
	return p, nil
}

func hasVerdicts(a *types.DeskAnswer) bool {
	raw := bytes.TrimSpace(a.ItemVerdicts)
	if len(raw) == 0 {
		return false
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return false
	}
	switch x := v.(type) {
	case nil:
		return false
	case map[string]any:
		return len(x) > 0
	case []any:
		return len(x) > 0
	default:
		return true
	}
}

// Always include after, including zero. Omitting it skips existing events.
func (d *Desk) Events(ctx context.Context, after int64, wait time.Duration) (types.DeskEvents, error) {
	var page types.DeskEvents
	if after < 0 || wait < 0 || wait > 30*time.Second {
		return page, types.ErrRejected
	}
	path := fmt.Sprintf("/events?after=%d&wait=%s", after, wait)
	if err := d.call(ctx, path, "", nil, &page); err != nil {
		return page, err
	}
	last := after
	for _, event := range page.Events {
		if event.Seq <= last || event.WorkspaceID != d.workspace || event.ThreadID == "" {
			return types.DeskEvents{}, types.ErrTransient
		}
		last = event.Seq
	}
	if page.Events == nil || page.NextCursor < last || page.HasMore && page.NextCursor == after {
		return types.DeskEvents{}, types.ErrTransient
	}
	return page, nil
}

func DeskEventHandle(event types.DeskEvent) string {
	return receipt{Ask: event.AskID, Thread: event.ThreadID}.handle()
}

func DeskEventResult(event types.DeskEvent) (types.PollResult, error) {
	switch event.Kind {
	case "decide", "answer.corrected":
		if event.Answer == nil && !event.Expired {
			return types.PollResult{}, types.ErrTransient
		}
	case "reply":
		// Free-form decisions arrive as decide. A follow-up never grants
		// approval, even if a snapshot answer was included in the event.
		if event.Entry == nil || strings.TrimSpace(event.Entry.Body) == "" {
			return types.PollResult{}, types.ErrTransient
		}
		event.Answer = nil
	default:
		return types.PollResult{}, nil
	}
	return deskResult(event.Answer, event.Entry, event.Version, event.ProposalRevision, event.Expired)
}

func (d *Desk) Reply(ctx context.Context, handle, body string, version int64) error {
	return d.postUpdate(ctx, handle, "reply", map[string]any{"body": body}, version)
}

func (d *Desk) Revise(ctx context.Context, handle string, proposal map[string]any, version int64) error {
	return d.postUpdate(ctx, handle, "revise", maps.Clone(proposal), version)
}

// Retries of the same versioned update share a key. A stale version is
// actionable for replies and revisions, unlike cleanup of a closed thread.
func (d *Desk) postUpdate(ctx context.Context, handle, verb string, fields map[string]any, version int64) error {
	r, err := parseHandle(handle)
	if err != nil {
		return err
	}
	if strings.TrimSpace(option(fields, "body")) == "" || version < 0 {
		return types.ErrRejected
	}
	fields["version"] = version
	data, err := json.Marshal(fields)
	if err != nil {
		return types.ErrRejected
	}
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(handle+"\n"+verb+"\n"+string(data))))
	fields["request_key"] = key
	return d.call(ctx, "/asks/"+url.PathEscape(r.Thread)+"/"+verb, key, fields, nil)
}
