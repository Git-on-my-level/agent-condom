package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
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
		if len(args) >= 3 && args[0] == "ask" && args[1] == "withdraw" &&
			response.Error.Code == "conflict" &&
			strings.TrimSpace(response.Error.Message) == "human attention request is already resolved" {
			log.Printf("acdm: anx ask withdraw %q: already resolved elsewhere", args[2])
			return nil
		}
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

type anxChoice struct{ label, text, legacy string }

// Derive the same labels from the saved envelope and judgment on send and answer.
func anxChoices(env types.Envelope, judged string) []anxChoice {
	recommend := env.Recommendation
	if recommend == "" {
		recommend = judged
	}
	if recommend == "" {
		recommend = "Proceed with the request"
	}
	choices := []anxChoice{{text: recommend}}
	seen := map[string]bool{recommend: true, "": true}
	for _, alt := range append(evidenceValues[string](env.Evidence, "alternatives"), env.Default) {
		if !seen[alt] && len(choices) < 6 {
			choices = append(choices, anxChoice{text: alt})
			seen[alt] = true
		}
	}
	if len(choices) == 1 {
		alt := "Defer the decision"
		if recommend == alt {
			alt = "Decline the request"
		}
		choices = append(choices, anxChoice{text: alt})
		seen[alt] = true
	}
	// Reserve old labels (including collision suffixes) so in-flight answers
	// cannot be mistaken for a new preview or a literal alternative.
	for i, c := range choices {
		choices[i].label = c.text
		if utf8.RuneCountInString(c.text) <= 240 {
			continue
		}
		name := fmt.Sprintf("Alternative %d", i)
		if i == 0 {
			name = "Recommendation"
		}
		legacy := name + " (see full text in details)"
		for seen[legacy] {
			legacy += "*"
		}
		choices[i].legacy = legacy
		seen[legacy] = true
	}
	judged = strings.Join(strings.Fields(judged), " ")
	for i, c := range choices {
		if c.legacy == "" {
			continue
		}
		label := judged
		if i != 0 || seen[label] || utf8.RuneCountInString(label) > 240 {
			preview := anxChoicePreview(c.text)
			if preview == "" {
				preview = "Review this choice"
			}
			label = preview
			for n := 2; seen[label]; n++ {
				label = fmt.Sprintf("%s (%d)", preview, n)
			}
		}
		choices[i].label = label
		seen[label] = true
	}
	return choices
}

func anxChoicePreview(text string) string {
	line := strings.Join(strings.Fields(text), " ")
	line = strings.TrimSpace(strings.TrimPrefix(line, "Recommendation:"))
	runes := []rune(line)
	const limit = 200
	for i, r := range runes[:min(len(runes), limit)] {
		if strings.ContainsRune(".!?", r) && (i+1 == len(runes) || runes[i+1] == ' ') {
			return string(runes[:i+1])
		}
	}
	if len(runes) <= limit {
		return line
	}
	// Leave room for the ellipsis, even for a single unbroken word.
	prefix := string(runes[:limit])
	if space := strings.LastIndexByte(prefix, ' '); space >= 0 {
		return prefix[:space] + "…"
	}
	return string(runes[:limit-1]) + "…"
}

// ExpandANXChoice restores the actual terms before the answer reaches callbacks
// or becomes a precedent. Free text and short choices pass through unchanged.
func ExpandANXChoice(item types.Escalation, answer string) string {
	var judged string
	if item.Judged != nil {
		judged = item.Judged.Recommendation
	}
	for _, choice := range anxChoices(item.Envelope, judged) {
		if choice.label == answer || (choice.legacy != "" && choice.legacy == answer) {
			return choice.text
		}
	}
	return answer
}

// ANX collects answers directly. Agent packets can carry private resolution
// commands, so build human details only from operational notices, evidence,
// and long choice text.
func anxDetails(situation, extra, notice string, choices []anxChoice, deliveryID string) string {
	normalize := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	situation = normalize(situation)
	var parts []string
	add := func(text string) {
		text = strings.TrimSpace(text)
		if text == "" {
			return
		}
		norm := normalize(text)
		if strings.Contains(situation, norm) || strings.Contains(normalize(strings.Join(parts, "\n\n")), norm) {
			return
		}
		parts = append(parts, text)
	}
	add(notice)
	add(extra)
	for _, choice := range choices {
		if choice.label == choice.text {
			continue
		}
		text := normalize(choice.text)
		if !strings.Contains(situation, text) && !strings.Contains(normalize(strings.Join(parts, "\n\n")), text) {
			parts = append(parts, choice.label+": "+choice.text)
		}
	}
	details := strings.Join(parts, "\n\n")
	if deliveryID != "" {
		marker := deliveryMarker(deliveryID)
		if strings.Contains(details, marker) {
			lines := slices.DeleteFunc(strings.Split(details, "\n"), func(line string) bool {
				return strings.TrimSpace(line) == marker
			})
			details = strings.TrimSpace(strings.Join(lines, "\n"))
		}
		details = strings.TrimSpace(details + "\n\n" + marker)
	}
	return details
}

func (d *ANXDriver) Deliver(ctx context.Context, req types.DeliverRequest) (types.DeliverResponse, error) {
	options := mergeOptions(d.options, req.Options)
	data := packetFields(types.DeliverRequest{Envelope: req.Envelope, Judged: req.Judged})
	situation := req.Envelope.Question
	if value := option(req.Envelope.Evidence, "situation"); value != "" {
		situation = value
	}
	// Both impact and why are required by anx ask.
	impact := strings.TrimSpace(option(req.Envelope.Evidence, "impact"))
	if impact == "" {
		impact = "No default action was specified."
		if req.Envelope.Default != "" {
			impact = "The requester specified a fallback if unanswered."
		}
	}
	why := req.Judged.Reasoning
	if value := option(req.Envelope.Evidence, "recommendation_why"); value != "" {
		why = value
	}
	if strings.TrimSpace(why) == "" {
		why = "No rationale was supplied."
	}
	choices := anxChoices(req.Envelope, req.Judged.Recommendation)
	details := anxDetails(situation, option(req.Envelope.Evidence, "details"), req.Notice, choices, req.DeliveryID)
	title := []rune(strings.Join(strings.Fields(data.Topic), " "))
	if len(title) > 160 {
		title = append(title[:159], '…')
	}
	args := []string{"ask", "--delivery", "none",
		"--situation", situation, "--impact", impact, "--recommend", choices[0].label, "--why", why,
		// Title equality does not identify a delivery. The details marker
		// and exact ask ID are the identities used by the router.
		"--again",
	}
	for _, choice := range choices[1:] {
		args = append(args, "--alt", choice.label)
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
