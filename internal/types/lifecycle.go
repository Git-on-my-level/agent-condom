package types

import (
	"encoding/json"
	"strings"
	"time"
)

// Outcome is the decision after applying the deterministic guard matrix.
type Outcome string

const (
	OutcomeChore      Outcome = "chore"
	OutcomeAutoAnswer Outcome = "auto_answer"
	OutcomeBounce     Outcome = "bounce"
	OutcomeHold       Outcome = "hold"
	OutcomeEscalate   Outcome = "escalate"
)

// Urgency determines the routing rules and delivery priority.
type Urgency string

const (
	UrgencyBlocking Urgency = "blocking"
	UrgencyAsync    Urgency = "async"
)

// JudgeSource records whether a judge ran successfully or rules alone applied.
type JudgeSource string

const (
	SourceJudge JudgeSource = "judge"
	SourceRules JudgeSource = "rules"
)

// ClassRemoval is a judge-declared removal of a deterministic class. Evidence
// must quote the request facts that exempt the class; an entry without it is
// ignored so wording alone never waives a class.
type ClassRemoval struct {
	Class    string `json:"class"`
	Evidence string `json:"evidence"`
}

// DecisionOption is one clickable choice proposed by the judge for an escalation.
type DecisionOption struct {
	ID            string `json:"id,omitempty"`
	Label         string `json:"label"`
	Value         string `json:"value,omitempty"`
	Recommended   bool   `json:"recommended,omitempty"`
	Consequence   string `json:"consequence,omitempty"`
	Reversibility string `json:"reversibility,omitempty"`
}

// UnmarshalJSON accepts either a structured option object or a bare string label.
func (o *DecisionOption) UnmarshalJSON(data []byte) error {
	var label string
	if err := json.Unmarshal(data, &label); err == nil {
		*o = DecisionOption{Label: label}
		return nil
	}
	type wire DecisionOption
	var w wire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	*o = DecisionOption(w)
	return nil
}

// JudgeOutput is the decision object emitted by an external judge before the
// guard matrix applies. Preserve the original JSON separately for replay.
type JudgeOutput struct {
	DuplicateOf    string           `json:"duplicate_of,omitempty"`
	Outcome        Outcome          `json:"outcome"`
	Classes        []string         `json:"classes,omitempty"`
	ClassesRemoved []ClassRemoval   `json:"classes_removed,omitempty"`
	Missing        []string         `json:"missing,omitempty"`
	Decision       string           `json:"decision,omitempty"`
	Recommendation string           `json:"recommendation,omitempty"`
	Options        []DecisionOption `json:"options,omitempty"`
	Reasoning      string           `json:"reasoning,omitempty"`
	Topic          string           `json:"topic,omitempty"`
	BlockingNow    bool             `json:"blocking_now,omitempty"`
	// CannotExecute reports that no agent can run the step, whether or not it
	// needs approval. It is never compatible with auto_answer.
	CannotExecute bool     `json:"cannot_execute,omitempty"`
	PrecedentIDs  []string `json:"precedent_ids,omitempty"`
}

// Judged preserves the guarded decision alongside the raw judge attempt so
// replay can recompute the guarded decision.
type Judged struct {
	ReturnOption    string           `json:"return_option,omitempty"`
	DuplicateOf     string           `json:"duplicate_of,omitempty"`
	Route           string           `json:"route,omitempty"` // First channel in the policy-selected fallback chain.
	EvaluatedAt     *time.Time       `json:"evaluated_at,omitempty"`
	Outcome         Outcome          `json:"outcome"`
	CannotExecute   bool             `json:"cannot_execute,omitempty"` // Hands-on work that no agent can run.
	Urgency         Urgency          `json:"urgency"`
	Classes         []string         `json:"classes,omitempty"`
	ClassesRemoved  []string         `json:"classes_removed,omitempty"`
	Missing         []string         `json:"missing,omitempty"`
	Decision        string           `json:"decision,omitempty"`
	Recommendation  string           `json:"recommendation,omitempty"`
	Options         []DecisionOption `json:"options,omitempty"`
	Reasoning       string           `json:"reasoning,omitempty"`
	Topic           string           `json:"topic,omitempty"`
	Guard           string           `json:"guard,omitempty"`
	Source          JudgeSource      `json:"source"`
	JudgeIndex      *int             `json:"judge_index,omitempty"` // Zero-based. Nil when no attempt applies.
	JudgeOutcome    Outcome          `json:"judge_outcome,omitempty"`
	JudgeError      string           `json:"judge_error,omitempty"`
	JudgeRaw        json.RawMessage  `json:"judge_raw,omitempty"`
	PrecedentsCited []string         `json:"precedents_cited,omitempty"`
}

// Override describes a guard that changed a valid judge outcome.
func (j Judged) Override() string {
	if j.Guard == "" || j.JudgeOutcome == "" || j.JudgeOutcome == j.Outcome {
		return ""
	}
	label := j.Guard
	if len(j.Classes) > 0 {
		label += " (class " + strings.Join(j.Classes, ", ") + ")"
	}
	return label
}

// EscalationState is the owner node's persisted lifecycle state.
type EscalationState string

const (
	StateReceived  EscalationState = "received"
	StateRouting   EscalationState = "routing"
	StateDeferred  EscalationState = "deferred"
	StateDelivered EscalationState = "delivered"
	StateParked    EscalationState = "parked"
	StateClosed    EscalationState = "closed"
)

// ClosedState explains the terminal transition of an escalation.
type ClosedState string

const (
	ClosedChore             ClosedState = "chore"
	ClosedDuplicate         ClosedState = "duplicate"
	ClosedAutoAnswered      ClosedState = "auto_answered"
	ClosedBounced           ClosedState = "bounced"
	ClosedResolved          ClosedState = "resolved"
	ClosedWithdrawn         ClosedState = "withdrawn"
	ClosedExpired           ClosedState = "expired"
	ClosedUndeliverable     ClosedState = "undeliverable"
	ClosedShadowed          ClosedState = "shadowed"
	ClosedAnsweredElsewhere ClosedState = "answered_elsewhere"
)

// ClosedInfo captures the terminal result and, when applicable, its answer.
type ClosedInfo struct {
	SupersededBy string      `json:"superseded_by,omitempty"`
	RelayedFrom  string      `json:"relayed_from,omitempty"`
	DeskVersion  int64       `json:"desk_version,omitempty"`
	Desk         *DeskAnswer `json:"desk,omitempty"`
	State        ClosedState `json:"state"`
	Choice       string      `json:"choice,omitempty"`
	Text         string      `json:"text,omitempty"`
	By           string      `json:"by,omitempty"`
	Surface      string      `json:"surface,omitempty"`
	DeliveryID   string      `json:"delivery_id,omitempty"`
	Reason       string      `json:"reason,omitempty"`
	ClosedAt     time.Time   `json:"closed_at"`
}

// Escalation is the canonical state stored by the intake node.
type Escalation struct {
	ID             string          `json:"id"`
	IdempotencyKey string          `json:"idempotency_key"`
	Project        string          `json:"project"`
	Mode           string          `json:"mode"`
	Envelope       Envelope        `json:"envelope"`
	State          EscalationState `json:"state"`
	Judged         *Judged         `json:"judged,omitempty"`
	Closed         *ClosedInfo     `json:"closed,omitempty"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

// DeliveryStatus is the persisted state of a channel delivery attempt.
type DeliveryStatus string

const (
	DeliverySettled   DeliveryStatus = "settled"
	DeliveryPending   DeliveryStatus = "pending"
	DeliveryDelivered DeliveryStatus = "delivered"
	DeliveryDeferred  DeliveryStatus = "deferred"
	DeliveryFailed    DeliveryStatus = "failed"
	DeliveryRejected  DeliveryStatus = "rejected"
	DeliveryUncertain DeliveryStatus = "uncertain"
	DeliveryWithdrawn DeliveryStatus = "withdrawn"
	DeliveryDismissed DeliveryStatus = "dismissed"
)

// Delivery records one channel attempt. AnswerTokenHash remains local when
// serializing the record to JSON.
type Delivery struct {
	DeliveryID      string         `json:"delivery_id"`
	EscalationID    string         `json:"escalation_id"`
	Channel         string         `json:"channel"`
	ChainIndex      int            `json:"chain_index"`
	Status          DeliveryStatus `json:"status"`
	Handle          string         `json:"handle,omitempty"`
	URL             string         `json:"url,omitempty"`
	AnswerTokenHash string         `json:"-"`
	Attempts        int            `json:"attempts"`
	NextRetryAt     *time.Time     `json:"next_retry_at,omitempty"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
}

// CallbackPhase identifies one terminal or informational notification.
type CallbackPhase string

const (
	CallbackPhaseFollowUp  CallbackPhase = "follow_up"
	CallbackPhaseCorrected CallbackPhase = "answer.corrected"
	CallbackPhaseRouted    CallbackPhase = "routed"
	CallbackPhaseClosed    CallbackPhase = "closed"
)

// CallbackStatus is the persisted status of an exec callback.
type CallbackStatus string

const (
	CallbackPending CallbackStatus = "pending"
	CallbackDone    CallbackStatus = "done"
	CallbackDead    CallbackStatus = "dead"
)

// CallbackRecord is an item in the transactional exec callback outbox.
type CallbackRecord struct {
	CallbackID   string         `json:"callback_id"`
	EscalationID string         `json:"escalation_id"`
	Phase        CallbackPhase  `json:"phase"`
	Status       CallbackStatus `json:"status"`
	Attempts     int            `json:"attempts"`
	NextRetryAt  *time.Time     `json:"next_retry_at,omitempty"`
	LastError    string         `json:"last_error,omitempty"`
}

// CallbackPayload is the exec callback's JSON input. Receivers use CallbackID
// to deduplicate retries. Routed notifications carry the delivered surface.
type CallbackPayload struct {
	Event      string        `json:"event,omitempty"`
	Body       string        `json:"body,omitempty"`
	DeliveryID string        `json:"delivery_id,omitempty"`
	Version    int64         `json:"version,omitempty"`
	CallbackID string        `json:"callback_id"`
	Phase      CallbackPhase `json:"phase"`
	Escalation Escalation    `json:"escalation"`
	Delivery   *Delivery     `json:"delivery,omitempty"`
}

// PendingAnswer is an answer recorded on a home node for an offline owner.
type PendingAnswer struct {
	DeliveryID   string     `json:"delivery_id"`
	OwnerNode    string     `json:"owner_node"`
	EscalationID string     `json:"escalation_id"`
	Choice       string     `json:"choice,omitempty"`
	Text         string     `json:"text,omitempty"`
	By           string     `json:"by,omitempty"`
	Surface      string     `json:"surface,omitempty"`
	Remember     string     `json:"remember,omitempty"`
	RememberDays int        `json:"remember_days,omitempty"`
	AllowOneTime bool       `json:"allow_one_time,omitempty"`
	RecordedAt   time.Time  `json:"recorded_at"`
	ForwardedAt  *time.Time `json:"forwarded_at,omitempty"`
}

// RememberAuto asks the resolving node to record the answered decision as a
// precedent built from the escalation itself. `acdm resolve` sends it unless
// --no-remember or an explicit --remember text is given.
const RememberAuto = "@auto"

// AutoRememberDays is the lifetime of an automatically recorded precedent.
const AutoRememberDays = 14

// PrecedentOption records one option presented to the human when a ruling was made.
type PrecedentOption struct {
	Label       string `json:"label"`
	Picked      bool   `json:"picked,omitempty"`
	Recommended bool   `json:"recommended,omitempty"`
}

// Precedent is a standing rule associated with a project and its classes.
type Precedent struct {
	ID                 string            `json:"id"`
	Project            string            `json:"project"`
	Classes            []string          `json:"classes"`
	RuleText           string            `json:"rule_text"`
	Question           string            `json:"question,omitempty"`
	Words              string            `json:"words,omitempty"`
	Options            []PrecedentOption `json:"options,omitempty"`
	Status             string            `json:"status,omitempty"`
	Condition          string            `json:"condition,omitempty"`
	SurvivingExcerpts  []string          `json:"surviving_excerpts,omitempty"`
	SourceEscalationID string            `json:"source_escalation_id,omitempty"`
	CreatedBy          string            `json:"created_by"`
	CreatedAt          time.Time         `json:"created_at"`
	ExpiresAt          *time.Time        `json:"expires_at,omitempty"`
	Active             bool              `json:"active"`
}

// AlertRecord tracks an active condition and its repeat schedule.
type AlertRecord struct {
	ID          string     `json:"id"`
	Condition   string     `json:"condition"`
	Active      bool       `json:"active"`
	LastAlertAt *time.Time `json:"last_alert_at,omitempty"`
	RepeatH     int        `json:"repeat_h"`
	ObjectIDs   []string   `json:"object_ids"`
}

// CorpusEntry is one JSONL record used for reporting and deterministic replay.
// Decision is the guarded outcome. Answer text is recorded in Judged.Decision.
type CorpusEntry struct {
	Guard          string          `json:"guard,omitempty"`
	Route          *string         `json:"route,omitempty"` // Nil in receipts without a known route.
	EvaluatedAt    *time.Time      `json:"evaluated_at,omitempty"`
	Envelope       Envelope        `json:"envelope"`
	JudgeRaw       json.RawMessage `json:"judge_raw,omitempty"`
	Decision       Outcome         `json:"decision"`
	Classes        []string        `json:"classes"`
	ClassesRemoved []string        `json:"classes_removed,omitempty"`
	Urgency        Urgency         `json:"urgency"`
	Missing        []string        `json:"missing"`
}

// PeerHealth is the response to the peer health endpoint.
type PeerHealth struct {
	Node          string   `json:"node"`
	Version       string   `json:"version"`
	ConfigHash    string   `json:"config_hash"`
	ChannelsHomed []string `json:"channels_homed"`
	OK            bool     `json:"ok"`
}

// PeerStatus is the local queue and breaker snapshot returned by a peer.
type PeerStatus struct {
	Node             string                  `json:"node"`
	Stock            map[EscalationState]int `json:"stock"`
	OldestOpenAgeSec int64                   `json:"oldest_open_age_sec"`
	DeadCallbacks    int                     `json:"dead_callbacks"`
	BreakerActive    bool                    `json:"breaker_active"`
}
