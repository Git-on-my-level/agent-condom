package types

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Driver is the shared contract for local, exec, and peer channels. A driver
// without polling support may return an empty PollResponse.
type Driver interface {
	Deliver(ctx context.Context, req DeliverRequest) (DeliverResponse, error)
	Find(ctx context.Context, req FindRequest) (FindResponse, error)
	Withdraw(ctx context.Context, req WithdrawRequest) error
	OpenCount(ctx context.Context, req OpenCountRequest) (OpenCountResponse, error)
	Poll(ctx context.Context, req PollRequest) (PollResponse, error)
}

var (
	// ErrTransient identifies a retryable failure (exec exit 10).
	ErrTransient = errors.New("transient driver failure")
	// ErrPermanent identifies a failure that advances the chain (exec exit 11).
	ErrPermanent = errors.New("permanent driver failure")
	// ErrRejected identifies invalid input refused before a write. Replaying the
	// same request cannot fix it, even after a channel recovers.
	ErrRejected = errors.New("invalid request rejected before send")
	// ErrUncertain identifies a delivery that may already exist, such as after
	// a timeout. The caller should reconcile it with Find before retrying.
	ErrUncertain = errors.New("uncertain driver result")
)

// BounceError is returned by a channel driver when a non-urgent decision fails
// structural delivery requirements and should be returned to the asker.
type BounceError struct {
	Missing []string
}

func (e *BounceError) Error() string {
	return "decision missing required fields: " + strings.Join(e.Missing, "; ")
}

// DeliverRequest contains the packet and delivery identity given to a driver.
type DeliverRequest struct {
	CheckDuplicate   bool           `json:"check_duplicate,omitempty"`
	DeliveryID       string         `json:"delivery_id"`
	EscalationID     string         `json:"escalation_id"`
	Envelope         Envelope       `json:"envelope"`
	Judged           Judged         `json:"judged"`
	RenderedPacket   string         `json:"rendered_packet"`
	Options          map[string]any `json:"options"`
	AnswerToken      string         `json:"answer_token"`
	SupersedesHandle string         `json:"-"`
	ExistingHandle   string         `json:"existing_handle"`
	// The owner sends notices separately so the home can render its own token.
	Notice       string `json:"notice,omitempty"`
	Notification bool   `json:"notification,omitempty"`
	// HumanBy is when the human's answer window closes on this channel. It
	// is never earlier than the envelope deadline, which is only the
	// agent's advisory wait. The channel's home sets it.
	HumanBy *time.Time `json:"human_by,omitempty"`
}

// DeliverResponse reports DeliveryDelivered, DeliveryDeferred or DeliverySettled.
type DeliverResponse struct {
	DeferredBy string         `json:"deferred_by,omitempty"`
	Status     DeliveryStatus `json:"status"`
	Handle     string         `json:"handle,omitempty"`
	URL        string         `json:"url,omitempty"`
}

// FindRequest looks up a delivery by its stable ID.
type FindRequest struct {
	DeliveryID string         `json:"delivery_id"`
	Options    map[string]any `json:"options"`
}

// FindResponse uses a nil handle to encode {"handle":null} when absent.
type FindResponse struct {
	Handle *string `json:"handle"`
}

// WithdrawRequest identifies the handle to close and the reason given to it.
type WithdrawRequest struct {
	Relay   *RelayRequest  `json:"relay,omitempty"`
	Handle  string         `json:"handle"`
	Reason  string         `json:"reason"`
	Options map[string]any `json:"options"`
	// DeliveryID names the local delivery being withdrawn so the shared-handle
	// check does not count that delivery as another live user. Never sent to
	// drivers or peers.
	DeliveryID string `json:"-"`
}

// WithdrawResponse is the JSON acknowledgement. Go drivers return an error on
// failure and nil on success.
type WithdrawResponse struct {
	OK bool `json:"ok"`
}

// OpenCountRequest asks the driver for its current open count.
type OpenCountRequest struct {
	Options map[string]any `json:"options"`
}

// OpenCountResponse carries the live count used to enforce max_open.
type OpenCountResponse struct {
	Open int `json:"open"`
}

// PollRequest selects the surface handles to query.
type PollRequest struct {
	Handles []string       `json:"handles"`
	Options map[string]any `json:"options"`
}

// PollResponse returns results keyed by the requested surface handle.
type PollResponse struct {
	Results map[string]PollResult `json:"results"`
}

// PollState is the current state of a polled surface handle.
type PollState string

const (
	PollOpen      PollState = "open"
	PollAnswered  PollState = "answered"
	PollDismissed PollState = "dismissed"
)

// PollResult includes answer details when State is PollAnswered.
type PollResult struct {
	Version          int64         `json:"version,omitempty"`
	ProposalRevision int64         `json:"proposal_revision,omitempty"`
	Expired          bool          `json:"expired,omitempty"`
	PendingFollowUp  *DeskFollowUp `json:"pending_follow_up,omitempty"`
	Desk             *DeskAnswer   `json:"desk,omitempty"`
	// Owner-only instructions. Neither can be supplied by an exec or peer driver.
	ExternalClosure  string        `json:"-"`
	FallbackCallback *CallbackSpec `json:"-"`
	State            PollState     `json:"state"`
	Choice           string        `json:"choice,omitempty"`
	Text             string        `json:"text,omitempty"`
	By               string        `json:"by,omitempty"`
}

type RelayRequest struct {
	Answer   string `json:"answer"`
	Evidence string `json:"evidence"`
}

type DeskFollowUp struct {
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
	Version   int64     `json:"version"`
}

type DeskEvents struct {
	Events     []DeskEvent `json:"events"`
	NextCursor int64       `json:"next_cursor"`
	HasMore    bool        `json:"has_more"`
	NextPollMS int64       `json:"next_poll_ms"`
}

type DeskEvent struct {
	Seq              int64           `json:"seq"`
	DeliveryID       string          `json:"delivery_id"`
	WorkspaceID      string          `json:"workspace_id"`
	AskID            string          `json:"ask_id"`
	ThreadID         string          `json:"thread_id"`
	Kind             string          `json:"kind"`
	Version          int64           `json:"version"`
	ProposalRevision int64           `json:"proposal_revision"`
	Entry            *DeskFollowUp   `json:"entry"`
	Answer           *DeskAnswer     `json:"answer"`
	Expired          bool            `json:"expired,omitempty"`
	RequestState     json.RawMessage `json:"request_state"`
	CreatedAt        time.Time       `json:"created_at"`
}

type DeskAnswer struct {
	OptionID         string `json:"option_id,omitempty"`
	Value            string `json:"value,omitempty"`
	Comment          string `json:"comment,omitempty"`
	ProposalRevision int64  `json:"proposal_revision,omitempty"`
	Text             string `json:"response_text"`
	Assurance        int    `json:"assurance"`
	Evidence         string `json:"evidence"`
	Relayer          string `json:"relayer"`
	Witness          string `json:"witness"`
	Human            string `json:"human"`
	// ItemVerdicts holds the per-item answers to a checklist ask, as Desk sent them.
	ItemVerdicts json.RawMessage `json:"item_verdicts,omitempty"`
	CreatedAt    time.Time       `json:"created_at"`
}
