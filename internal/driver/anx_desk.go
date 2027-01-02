package driver

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/Git-on-my-level/agent-condom/internal/netaddr"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

type Desk struct {
	base, workspace, token, webhook, subject string
	requireOptions                           bool
	client                                   http.Client
}

func newDesk(options map[string]any, timeout time.Duration) (*Desk, error) {
	base, workspace := option(options, "desk_url"), option(options, "workspace_id")
	defaultEnv := "ANX_DESK_TOKEN"
	// Preserve the original channel's token source. Never try a second
	// credential when the configured variable is absent.
	if options["desk_url"] == nil && options["workspace_id"] == nil {
		base, workspace = option(options, "base_url"), option(options, "workspace")
		defaultEnv = "ACDM_ANX_TOKEN"
	} else if options["base_url"] != nil || options["workspace"] != nil {
		return nil, errors.New("anx_desk cannot mix desk_url/workspace_id with base_url/workspace")
	}
	base = strings.TrimRight(base, "/")
	u, err := url.Parse(base)
	workspace = strings.TrimSpace(workspace)
	env := cmp.Or(option(options, "token_env"), defaultEnv)
	token := strings.TrimSpace(os.Getenv(env))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || workspace == "" || workspace == "." || workspace == ".." {
		return nil, errors.New("anx_desk requires an HTTP(S) desk_url and workspace_id (or base_url and workspace)")
	}
	if token == "" {
		return nil, fmt.Errorf("missing Desk bearer token in %s", env)
	}
	var transport http.RoundTripper
	if u.Scheme == "http" {
		if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !netaddr.Private(ip) {
			return nil, errDeskPublicHTTP
		}
		tr := http.DefaultTransport.(*http.Transport).Clone()
		dialer := &net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
			Control: func(_, address string, _ syscall.RawConn) error {
				if remote, err := netip.ParseAddrPort(address); err != nil || !netaddr.Private(remote.Addr()) {
					return errDeskPublicHTTP
				}
				return nil
			},
		}
		tr.DialContext = dialer.DialContext
		tr.Proxy = nil
		transport = tr
	}
	reqOpts, _ := options["require_options"].(bool)
	return &Desk{base: base + "/v2/" + url.PathEscape(workspace), workspace: workspace, token: token, webhook: option(options, "webhook_url"), subject: option(options, "subject_ref"), requireOptions: reqOpts,
		client: http.Client{Transport: transport, Timeout: cmp.Or(timeout, 40*time.Second), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

var errDeskPublicHTTP = errors.New("refusing to send Desk bearer token over plain http to a public address; use https")

var ErrDeskConflict = errors.New("Desk version conflict")
var ErrNoDeskEvents = errors.New("Desk events unsupported")
var errMissing = errors.New("Desk ask missing")

func (d *Desk) call(ctx context.Context, path, key string, in, out any) error {
	if in == nil {
		return d.send(ctx, path, key, "application/json", nil, out)
	}
	data, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("%w: %v", types.ErrRejected, err)
	}
	return d.send(ctx, path, key, "application/json", data, out)
}

// send posts data, or gets path when data is nil.
func (d *Desk) send(ctx context.Context, path, key, contentType string, data []byte, out any) error {
	method, failure := http.MethodGet, types.ErrTransient
	var body io.Reader
	if data != nil {
		method, failure = http.MethodPost, types.ErrUncertain
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, d.base+path, body)
	if err != nil {
		return fmt.Errorf("%w: invalid Desk request", types.ErrPermanent)
	}
	req.Header.Set("Authorization", "Bearer "+d.token)
	req.Header.Set("Content-Type", contentType)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	res, err := d.client.Do(req)
	if err != nil {
		if errors.Is(err, errDeskPublicHTTP) {
			return fmt.Errorf("%w: %w", types.ErrPermanent, err)
		}
		return fmt.Errorf("%w: Desk %s: %w", failure, method, err)
	}
	defer res.Body.Close()
	code := res.StatusCode
	withdraw := method == http.MethodPost && strings.HasSuffix(path, "/withdraw")
	switch {
	case withdraw && (code == http.StatusNotFound || code == http.StatusGone):
		// The target is already gone. There is nothing left to withdraw.
		return nil
	case (code == 404 || code == 405) && strings.HasPrefix(path, "/events?"):
		return ErrNoDeskEvents
	case code == 404 && strings.HasPrefix(path, "/asks?key="):
		return errMissing
	case code == 409 && method == "POST":
		return ErrDeskConflict
	case code == 429:
		failure = types.ErrTransient
	case !withdraw && (code == 400 || code == 422):
		failure = types.ErrRejected
	case code >= 300 && code < 500 && code != 408:
		failure = types.ErrPermanent
	case code >= 200 && code < 300:
		if out == nil {
			return nil
		}
		data, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
		if err != nil || json.Unmarshal(data, out) != nil {
			return fmt.Errorf("%w: invalid Desk response", failure)
		}
		return nil
	}
	return fmt.Errorf("%w: Desk %s HTTP %d", failure, method, code)
}

// Persist both opaque IDs so cleanup after a restart targets the thread.
type receipt struct {
	Ask    string `json:"ask_id"`
	Thread string `json:"thread_id"`
}

// Create and Find include the workspace. Poll rows omit it.
type deskReceipt struct {
	receipt
	Workspace string `json:"workspace_id"`
}

func (r receipt) handle() string {
	if strings.TrimSpace(r.Ask) == "" || strings.TrimSpace(r.Thread) == "" {
		return ""
	}
	b, _ := json.Marshal(r)
	return string(b)
}

func parseHandle(h string) (receipt, error) {
	var r receipt
	if json.Unmarshal([]byte(h), &r) != nil || r.handle() == "" || r.Thread == "." || r.Thread == ".." {
		return r, fmt.Errorf("%w: invalid Desk handle", types.ErrPermanent)
	}
	return r, nil
}

func (d *Desk) Deliver(ctx context.Context, q types.DeliverRequest) (types.DeliverResponse, error) {
	var out types.DeliverResponse
	if strings.TrimSpace(q.DeliveryID) == "" {
		return out, types.ErrRejected
	}
	e, j := q.Envelope, q.Judged
	ev := e.Evidence
	choices, rec, err := deskOptions(q)
	if err != nil {
		return out, err
	}
	facts, overflow := deskEvidence(ev)
	requireOptions := d.requireOptions
	if v, ok := q.Options["require_options"].(bool); ok {
		requireOptions = v
	}
	var flagNotice, steps string
	fullRec := rec
	if requireOptions && !q.Notification && j.Outcome != types.OutcomeBounce {
		if missing := validateStructuredDesk(q, choices, rec); len(missing) > 0 {
			urgent := e.P0 || j.Urgency == types.UrgencyBlocking || e.EffectiveKind() != types.DefaultKind
			if !urgent {
				return out, &types.BounceError{Missing: missing}
			}
			summary := strings.Join(missing, "; ")
			flagNotice = "[Flagged: delivered urgently with incomplete options/recommendation — " + summary + "]"
			flagItem := evidenceItem{Label: "unstructured_urgent", Value: shortenRunes(summary, 512)}
			if len(facts) >= 12 {
				evicted := facts[len(facts)-1]
				if overflow != "" {
					overflow = evicted.Label + ": " + evicted.Value + "\n" + overflow
				} else {
					overflow = evicted.Label + ": " + evicted.Value
				}
				facts[len(facts)-1] = flagItem
			} else {
				facts = append(facts, flagItem)
			}
			if utf8.RuneCountInString(rec) > maxDeskRecommendation {
				rec = shortenRunes(rec, maxDeskRecommendation)
			}
		}
	}
	if j.CannotExecute {
		// An asker recommendation or a length limit must not hide the steps.
		if requireOptions {
			rec = shortenRunes(rec, maxDeskRecommendation)
		}
		full := strings.TrimSpace(j.Recommendation)
		if full != "" && full != rec {
			steps = "Steps: " + full
		}
		if fullRec != rec && fullRec != full {
			steps = strings.TrimSpace(steps + "\nRecommendation: " + fullRec)
		}
	}
	details := cmp.Or(option(ev, "details"), option(ev, "body"))
	supportsReplies, _ := ev["supports_replies"].(bool)
	links := evidenceValues[reviewLink](ev, "review_links")
	if e.Subject != nil && e.Subject.URL != "" {
		links = append(links, reviewLink{"Subject", e.Subject.URL})
	}
	if links == nil {
		links = []reviewLink{}
	}
	ask := map[string]any{
		"idempotency_key": q.DeliveryID, "title": cmp.Or(j.Topic, e.Question, q.Notice),
		"body":        strings.TrimSpace(strings.Join([]string{flagNotice, q.Notice, steps, details, overflow}, "\n")),
		"subject_ref": cmp.Or(e.SubjectRef, option(ev, "subject_ref"), externalKey(e), d.subject),
		"situation":   cmp.Or(option(ev, "situation"), e.Question), "impact": option(ev, "impact"),
		"approval": e.Kind == "human_gate" || e.Kind == "ui_approval", "recommendation": rec,
		"why":     cmp.Or(option(ev, "recommendation_why"), option(ev, "why"), j.Reasoning),
		"options": choices, "review_links": links, "webhook_url": d.webhook,
	}
	ask["if_no_answer"] = cmp.Or(option(ev, "if_no_answer"), option(ev, "proposed_default"), e.Default)
	ask["supports_replies"] = supportsReplies
	ask["request_state"] = map[string]string{"escalation_id": q.EscalationID, "delivery_id": q.DeliveryID}
	ask["evidence"] = facts
	if q.HumanBy != nil {
		ask["expires_at"] = q.HumanBy
	}
	// A notice reports on the ask. It must get through even if an attachment
	// cannot, and must not collect verdicts.
	if !q.Notification {
		if len(e.DashboardLinks) > 0 {
			ask["dashboard_links"] = e.DashboardLinks
		}
		if len(e.Visuals) > 0 {
			ask["visuals"] = e.Visuals
		}
		if len(e.Items) > 0 {
			ask["items"] = e.Items
		}
	}
	if q.SupersedesHandle != "" {
		prior, err := parseHandle(q.SupersedesHandle)
		if err != nil {
			return out, err
		}
		ask["supersedes"] = prior.Thread
	}
	if len(e.Attachments) > 0 && !q.Notification {
		attachments, err := d.attach(ctx, q.DeliveryID, e.Attachments)
		if err != nil {
			// The engine logs only the failure class. Name the attachment here.
			log.Printf("acdm: Desk delivery %s: %v", q.DeliveryID, err)
			return out, err
		}
		ask["attachments"] = attachments
	}
	var r deskReceipt
	err = d.call(ctx, "/asks", q.DeliveryID, ask, &r)
	if errors.Is(err, ErrDeskConflict) {
		// Same-key replays return 200. A conflict is a different payload,
		// so neither the old receipt nor its answer belongs to this request.
		return out, fmt.Errorf("%w: Desk idempotency conflict", types.ErrRejected)
	}
	if err == nil && (r.Workspace != d.workspace || r.handle() == "") {
		err = types.ErrUncertain
	}
	if errors.Is(err, types.ErrUncertain) && ctx.Err() == nil {
		found, findErr := d.Find(ctx, types.FindRequest{DeliveryID: q.DeliveryID})
		if findErr == nil && found.Handle != nil {
			return types.DeliverResponse{Status: types.DeliveryDelivered, Handle: *found.Handle}, nil
		}
	}
	if err != nil {
		return out, err
	}
	return types.DeliverResponse{Status: types.DeliveryDelivered, Handle: r.handle()}, nil
}

func (d *Desk) Find(ctx context.Context, q types.FindRequest) (types.FindResponse, error) {
	var r deskReceipt
	var out types.FindResponse
	err := d.call(ctx, "/asks?key="+url.QueryEscape(q.DeliveryID), "", nil, &r)
	if errors.Is(err, errMissing) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	h := r.handle()
	if r.Workspace != d.workspace || h == "" {
		return out, types.ErrTransient
	}
	out.Handle = &h
	return out, nil
}

func (d *Desk) Poll(ctx context.Context, q types.PollRequest) (types.PollResponse, error) {
	out := types.PollResponse{Results: map[string]types.PollResult{}}
	// The router polls channels serially. Ask for a snapshot so one open
	// question cannot stall other channels or exhaust a peer's timeout.
	for batch := range slices.Chunk(q.Handles, 100) {
		if err := d.pollBatch(ctx, batch, out.Results); err != nil {
			return types.PollResponse{}, err
		}
	}
	return out, nil
}

func (d *Desk) pollBatch(ctx context.Context, handles []string, results map[string]types.PollResult) error {
	ids := make([]string, 0, len(handles))
	wanted := map[receipt]string{}
	for _, h := range handles {
		if strings.HasPrefix(h, "event:") {
			continue
		}
		r, err := parseHandle(h)
		if err != nil {
			return err
		}
		ids = append(ids, r.Ask)
		wanted[r] = h
	}
	if len(ids) == 0 {
		return nil
	}
	var data struct {
		Asks []struct {
			receipt
			Version          int64               `json:"version"`
			ProposalRevision int64               `json:"proposal_revision"`
			Expired          bool                `json:"expired"`
			PendingFollowUp  *types.DeskFollowUp `json:"pending_follow_up"`
			Closed           *time.Time          `json:"closed_at"`
			Answer           *types.DeskAnswer   `json:"answer"`
		}
	}
	if err := d.call(ctx, "/asks?ids="+url.QueryEscape(strings.Join(ids, ","))+"&wait=0s", "", nil, &data); err != nil {
		return err
	}
	if data.Asks == nil {
		return types.ErrTransient
	}
	for _, ask := range data.Asks {
		h, ok := wanted[ask.receipt]
		if !ok {
			continue
		}
		result, err := deskResult(ask.Answer, ask.PendingFollowUp, ask.Version, ask.ProposalRevision, ask.Expired)
		if err != nil {
			return err
		}
		if ask.Closed != nil && ask.Answer == nil {
			result.State = types.PollDismissed
			result.PendingFollowUp = nil
		}
		results[h] = result
	}
	return nil
}

func (d *Desk) OpenCount(ctx context.Context, _ types.OpenCountRequest) (types.OpenCountResponse, error) {
	var v struct {
		Count *int `json:"open_count"`
	}
	if err := d.call(ctx, "/asks/open-count", "", nil, &v); err != nil {
		return types.OpenCountResponse{}, err
	}
	if v.Count == nil || *v.Count < 0 {
		return types.OpenCountResponse{}, types.ErrTransient
	}
	return types.OpenCountResponse{Open: *v.Count}, nil
}

func (d *Desk) update(ctx context.Context, h, verb string, payload map[string]any) error {
	r, err := parseHandle(h)
	if err != nil {
		return err
	}
	payload["version"] = 0
	err = d.call(ctx, "/asks/"+url.PathEscape(r.Thread)+"/"+verb, "", payload, nil)
	if errors.Is(err, ErrDeskConflict) {
		if verb == "witness" {
			// A different evidence reference also causes a conflict.
			return fmt.Errorf("%w: Desk witness conflict", types.ErrRejected)
		}
		log.Printf("acdm: Desk %s %q: already resolved elsewhere", verb, h)
		return nil
	}
	return err
}

func (d *Desk) Withdraw(ctx context.Context, q types.WithdrawRequest) error {
	if strings.HasPrefix(q.Handle, "event:") {
		log.Printf("acdm: Desk withdraw %q: ignoring retired v1 handle", q.Handle)
		return nil
	}
	if q.Relay != nil {
		return d.Relay(ctx, q.Handle, q.Relay.Answer, q.Relay.Evidence)
	}
	return d.update(ctx, q.Handle, "withdraw", map[string]any{"reason": q.Reason})
}

func (d *Desk) Relay(ctx context.Context, h, answer, evidence string) error {
	if strings.TrimSpace(evidence) == "" || strings.TrimSpace(answer) == "" {
		return types.ErrRejected
	}
	return d.update(ctx, h, "relay", map[string]any{"answer": answer, "evidence": evidence})
}

// Witness attests to an existing relay. Desk takes the answer from that relay.
func (d *Desk) Witness(ctx context.Context, h, _ string, evidence string) error {
	return d.update(ctx, h, "witness", map[string]any{"evidence": evidence})
}

func (d *Desk) Claim(ctx context.Context) (map[string]any, error) {
	var v struct{ Delivery map[string]any }
	err := d.call(ctx, "/deliveries/claim", "", struct{}{}, &v)
	return v.Delivery, err
}

func (d *Desk) Ack(ctx context.Context, id string) error {
	if id == "" || id == "." || id == ".." {
		return types.ErrRejected
	}
	var v struct{ Status string }
	if err := d.call(ctx, "/deliveries/"+url.PathEscape(id)+"/ack", "", struct{}{}, &v); err != nil {
		return err
	}
	if v.Status != "acknowledged" {
		return types.ErrUncertain
	}
	return nil
}

type reviewLink struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

// Decode the structured evidence consistently for directly constructed
// envelopes and envelopes decoded from JSON.
func evidenceValues[T any](evidence map[string]any, key string) []T {
	body, err := json.Marshal(evidence[key])
	if err != nil {
		return nil
	}
	var values []T
	if json.Unmarshal(body, &values) != nil {
		return nil
	}
	return values
}

func externalKey(e types.Envelope) string {
	var key string
	if e.Subject != nil {
		key = e.Subject.Key
	}
	return cmp.Or(e.SubjectKey, e.ExternalRef, option(e.Evidence, "subject_key"), option(e.Evidence, "external_ref"), key)
}
