package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

// ANXDriver files and monitors asks scoped to the configured workspace and
// identity. Its handles are opaque ask IDs returned by the CLI.
type ANXDriver struct {
	cmd     command
	options map[string]any
}

func NewANXDriver(runner CommandRunner, timeout time.Duration) *ANXDriver {
	return &ANXDriver{cmd: newCommand([]string{"anx", "--json"}, runner, timeout)}
}

func (d *ANXDriver) call(ctx context.Context, options map[string]any, out any, args ...string) error {
	var scoped []string
	if workspace := option(options, "workspace"); workspace != "" {
		scoped = append(scoped, "--workspace", workspace)
	}
	if identity := option(options, "identity"); identity != "" {
		scoped = append(scoped, "--as", identity)
	}
	body, err := d.cmd.run(ctx, nil, append(scoped, args...)...)
	if errors.Is(err, types.ErrUncertain) {
		return err
	}
	var response struct {
		OK     *bool
		Result json.RawMessage
		Error  struct {
			Code      string
			Message   string
			Retryable bool
			WriteSent *bool `json:"write_sent"`
		}
	}
	if json.Unmarshal(body, &response) != nil || response.OK == nil {
		if err != nil && exitCode(err) == -1 {
			return fmt.Errorf("%w: anx %s could not run", types.ErrPermanent, args[0])
		}
		return invalidResponse(anxVerb(args))
	}
	if !*response.OK {
		detail := strings.TrimSpace(response.Error.Code)
		if msg := strings.TrimSpace(response.Error.Message); msg != "" {
			if detail != "" {
				detail += ": " + msg
			} else {
				detail = msg
			}
		}
		if detail != "" {
			detail = " (" + detail + ")"
		}
		permanentCode := response.Error.Code == "invalid_flags" || response.Error.Code == "persona_unknown"
		switch {
		case anxVerb(args) == "deliver" && response.Error.WriteSent != nil && *response.Error.WriteSent:
			return fmt.Errorf("%w: anx ask did not confirm creation%s", types.ErrUncertain, detail)
		case anxVerb(args) == "deliver" && response.Error.Code == "invalid_request" &&
			response.Error.WriteSent != nil && !*response.Error.WriteSent:
			return fmt.Errorf("%w: %w: anx ask%s", types.ErrPermanent, types.ErrRejected, detail)
		case response.Error.Retryable && !permanentCode:
			return fmt.Errorf("%w: anx %s failed%s", types.ErrTransient, args[0], detail)
		default:
			return fmt.Errorf("%w: anx %s rejected the request%s", types.ErrPermanent, args[0], detail)
		}
	}
	if out != nil && (len(response.Result) == 0 || string(response.Result) == "null" || json.Unmarshal(response.Result, out) != nil) {
		return invalidResponse(anxVerb(args))
	}
	return nil
}

func anxVerb(args []string) string {
	if args[0] == "ask" && len(args) > 2 && args[1] == "--delivery" {
		return "deliver"
	}
	return args[0]
}

type reviewLink struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

func (d *ANXDriver) Deliver(ctx context.Context, req types.DeliverRequest) (types.DeliverResponse, error) {
	req.Options = mergeOptions(d.options, req.Options)
	options := req.Options
	data := packetFields(req)
	situation := req.Envelope.Question
	if value := option(req.Envelope.Evidence, "situation"); value != "" {
		situation = value
	}
	impact := option(req.Envelope.Evidence, "impact")
	if impact == "" {
		impact = "This decision determines how the requester proceeds."
	}
	recommend := data.Recommendation
	if recommend == "" {
		recommend = "Proceed with the request"
	}
	why := req.Judged.Reasoning
	if value := option(req.Envelope.Evidence, "recommendation_why"); value != "" {
		why = value
	}
	if why == "" {
		why = "See the request for context on this decision."
	}
	details := strings.TrimSpace(req.RenderedPacket)
	if details == "" && option(options, "packet_template") != "" {
		var err error
		details, err = RenderPacket(req)
		if err != nil {
			return types.DeliverResponse{}, err
		}
	}
	// ANX limits each answer button to 240 Unicode characters. Keep the full
	// terms together in the details rather than dropping a trailing condition.
	button := func(label, text string) string {
		if utf8.RuneCountInString(text) <= 240 {
			return text
		}
		details = strings.TrimSpace(details + "\n\n" + label + ": " + text)
		return label + " (see full text in details)"
	}
	action := button("Recommendation", recommend)
	if req.DeliveryID != "" && !hasMarker(details, req.DeliveryID) {
		details = strings.TrimSpace(details + "\n\n" + deliveryMarker(req.DeliveryID))
	}
	title := []rune(strings.Join(strings.Fields(data.Topic), " "))
	if len(title) > 160 {
		title = append(title[:159], '…')
	}
	args := []string{"ask", "--delivery", "none",
		"--situation", situation, "--impact", impact, "--recommend", action, "--why", why,

		// Title equality does not identify a delivery. The details marker
		// and exact ask ID are the identities used by the router.
		"--again",
	}
	alternatives := evidenceValues[string](req.Envelope.Evidence, "alternatives")
	seen := map[string]bool{recommend: true, "": true}
	n := 0
	for _, alt := range append(alternatives, req.Envelope.Default) {
		if !seen[alt] && n < 5 {
			n++
			args = append(args, "--alt", button(fmt.Sprintf("Alternative %d", n), alt))
			seen[alt] = true
		}
	}
	if n == 0 {
		alt := "Defer the decision"
		if recommend == alt {
			alt = "Decline the request"
		}
		args = append(args, "--alt", alt)
	}
	args = append(args, "--details", details)
	links := evidenceValues[reviewLink](req.Envelope.Evidence, "review_links")
	if data.SubjectURL != "" {
		links = append(links, reviewLink{Label: "Subject", URL: data.SubjectURL})
	}
	linkURLs := make(map[string]bool)
	for _, link := range links {
		if link.URL == "" || linkURLs[link.URL] {
			continue
		}
		label := link.Label
		if label == "" {
			label = "Review"
		}
		args = append(args, "--review-link", label+"="+link.URL)
		linkURLs[link.URL] = true
	}
	if req.Envelope.P0 {
		args = append(args, "--priority", "p0")
	}
	if req.Envelope.Deadline != nil {
		args = append(args, "--by", req.Envelope.Deadline.Format(time.RFC3339))
	}
	if subject := option(options, "subject_ref"); subject != "" {
		args = append(args, "--subject-ref", subject)
	}
	if req.Envelope.Default != "" {
		args = append(args, "--if-no-answer", req.Envelope.Default)
	}
	args = append(args, "--", string(title))
	var result anxItem
	if err := d.call(ctx, options, &result, args...); err != nil {
		return types.DeliverResponse{}, err
	}
	if result.ID == "" {
		return types.DeliverResponse{}, invalidResponse("deliver")
	}
	return types.DeliverResponse{Status: types.DeliveryDelivered, Handle: result.ID, URL: result.URL}, nil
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

type anxItem struct {
	ID      string `json:"ask_id"`
	URL     string
	Status  string
	Details string
	Answer  *struct {
		Outcome   string
		Text      string
		Responder string
	}
}

func (d *ANXDriver) list(ctx context.Context, options map[string]any, status string) ([]anxItem, error) {
	var out struct{ Items *[]anxItem }
	err := d.call(ctx, options, &out, "inbox", "list", "--status", status)
	if err != nil {
		return nil, err
	}
	if out.Items == nil {
		return nil, invalidResponse("inbox list")
	}
	return *out.Items, nil
}

func (d *ANXDriver) OpenCount(ctx context.Context, req types.OpenCountRequest) (types.OpenCountResponse, error) {
	items, err := d.list(ctx, mergeOptions(d.options, req.Options), "open")
	return types.OpenCountResponse{Open: len(items)}, err
}

func (d *ANXDriver) Find(ctx context.Context, req types.FindRequest) (types.FindResponse, error) {
	options := mergeOptions(d.options, req.Options)
	items, err := d.list(ctx, options, "open")
	if err != nil {
		return types.FindResponse{}, err
	}
	for _, item := range items {
		if item.ID == "" {
			continue
		}
		details := item.Details
		if details == "" {
			var out struct {
				ID    string `json:"ask_id"`
				Event struct{ Payload struct{ Details string } }
			}
			if err := d.call(ctx, options, &out, "inbox", "get", item.ID); err != nil {
				return types.FindResponse{}, err
			}
			if out.ID != item.ID && out.ID != strings.TrimPrefix(item.ID, "event:") {
				return types.FindResponse{}, invalidResponse("inbox get")
			}
			details = out.Event.Payload.Details
		}
		if hasMarker(details, req.DeliveryID) {
			return types.FindResponse{Handle: &item.ID}, nil
		}
	}
	return types.FindResponse{}, nil
}

func (d *ANXDriver) Withdraw(ctx context.Context, req types.WithdrawRequest) error {
	return d.call(ctx, mergeOptions(d.options, req.Options), nil, "ask", "withdraw", req.Handle, "--reason", req.Reason)
}

func (d *ANXDriver) Poll(ctx context.Context, req types.PollRequest) (types.PollResponse, error) {
	out := types.PollResponse{Results: make(map[string]types.PollResult)}
	if len(req.Handles) == 0 {
		return out, nil
	}
	items, err := d.list(ctx, mergeOptions(d.options, req.Options), "all")
	if err != nil {
		return types.PollResponse{}, err
	}
	byID := make(map[string]anxItem, len(items))
	for _, item := range items {
		byID[item.ID] = item
	}
	for _, handle := range req.Handles {
		item, exists := byID[handle]
		switch {
		case !exists:
			// A projection may lag or omit older answers. Absence is
			// insufficient evidence to dismiss a delivery.
			continue
		case item.Status == "answered" && item.Answer != nil:
			out.Results[handle] = types.PollResult{
				State: types.PollAnswered, Choice: item.Answer.Outcome,
				Text: item.Answer.Text, By: item.Answer.Responder,
			}
		case item.Status == "open":
			out.Results[handle] = types.PollResult{State: types.PollOpen}
		case item.Status == "withdrawn" || item.Status == "dismissed" || item.Status == "expired":
			out.Results[handle] = types.PollResult{State: types.PollDismissed}
		}
	}
	return out, nil
}

var _ types.Driver = (*ANXDriver)(nil)
