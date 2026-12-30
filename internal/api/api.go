// Package api implements the node-local HTTP API and its client.
package api

import (
	"context"
	"errors"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const MaxWait = 25 * time.Second

// Service adapts the owner runtime to HTTP. Implementations classify errors
// with the sentinels below and honor cancellation on reads.
type Service interface {
	Submit(context.Context, types.Envelope) (escalation types.Escalation, created bool, err error)
	Get(context.Context, string) (types.Escalation, error)
	Withdraw(context.Context, string, string) error
	Reply(context.Context, string, ReplyRequest) error
	// Decide verifies the token against an eligible delivery for this escalation
	// and applies the first answer and optional precedent atomically. Return
	// ErrForbidden for a credential mismatch, including an unknown delivery.
	Decide(context.Context, DecideRequest) (DecideResult, error)
	ListRules(context.Context) ([]types.Precedent, error)
	AddRule(context.Context, AddRuleRequest) (types.Precedent, error)
	ExpireRule(context.Context, string) error
	Report(context.Context, time.Time) (Report, error)
	Status(context.Context) (types.PeerStatus, error)
	SetMode(context.Context, string, string) error
	RetryCallback(context.Context, string) error
	DropCallback(context.Context, string) error
}

type ReplyRequest struct {
	Body    string `json:"body"`
	Version int64  `json:"version,omitempty"`
}

type WithdrawRequest struct {
	Reason string `json:"reason,omitempty"`
}

var (
	ErrInvalid             = errors.New("invalid request")
	ErrNotFound            = errors.New("not found")
	ErrForbidden           = errors.New("invalid answer token")
	ErrConflict            = errors.New("conflict")
	ErrIdempotencyConflict = errors.New("idempotency_conflict")
	ErrUnreachable         = errors.New("local acdm node unreachable")
)

type DecideRequest struct {
	ID           string `json:"id"`
	DeliveryID   string `json:"delivery_id,omitempty"`
	Token        string `json:"token"`
	Choice       string `json:"choice,omitempty"`
	Text         string `json:"text,omitempty"`
	By           string `json:"by,omitempty"`
	Remember     string `json:"remember,omitempty"`
	RememberDays int    `json:"remember_days,omitempty"` // Zero uses the service default.
	AllowOneTime bool   `json:"allow_one_time,omitempty"`
}

// DecideResult contains the local escalation or a receipt from its remote home.
// Local decisions retain the existing top-level escalation fields.
type DecideResult struct {
	*types.Escalation
	Message string `json:"message,omitempty"`
}

type AddRuleRequest struct {
	Project      string     `json:"project"`
	Classes      []string   `json:"classes,omitempty"`
	RuleText     string     `json:"rule_text"`
	Question     string     `json:"question,omitempty"`
	Words        string     `json:"words,omitempty"`
	Status       string     `json:"status,omitempty"`
	Condition    string     `json:"condition,omitempty"`
	CreatedBy    string     `json:"created_by,omitempty"`
	ExpiresAt    *time.Time `json:"expires_at,omitempty"`
	AllowOneTime bool       `json:"allow_one_time,omitempty"`
}

type Report struct {
	Date         string                    `json:"date"`
	IntakeByMode map[string]int            `json:"intake_by_mode"`
	Outcomes     map[types.ClosedState]int `json:"outcomes"`
	Withdrawals  map[string]string         `json:"withdrawals,omitempty"`
	AutoAnswers  []types.Escalation        `json:"auto_answers"`
	ShadowJudged int                       `json:"shadow_judged"`
}

type ModeRequest struct {
	Mode string `json:"mode"`
}

type Health struct {
	OK bool `json:"ok"`
}

// Getter is the read side of the escalation API.
type Getter interface {
	Get(context.Context, string, time.Duration) (types.Escalation, error)
}

// Await repeats bounded long polls within a total budget. When its own budget
// expires it returns the last known snapshot. Cancellation of ctx still fails.
func Await(ctx context.Context, client Getter, current types.Escalation, wait time.Duration) (types.Escalation, error) {
	if wait <= 0 || current.State == types.StateClosed {
		return current, nil
	}
	waitCtx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	deadline, _ := waitCtx.Deadline()
	for current.State != types.StateClosed {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return current, ctx.Err()
		}
		next, err := client.Get(waitCtx, current.ID, min(remaining, MaxWait))
		if err != nil {
			if ctx.Err() == nil && waitCtx.Err() == context.DeadlineExceeded {
				return current, nil
			}
			return current, err
		}
		current = next
	}
	return current, nil
}
