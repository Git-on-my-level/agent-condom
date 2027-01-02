package peer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const (
	AlertOwnerOffline = "owner_offline"
	offlineAlertAfter = 30 * time.Minute
	answerTick        = 30 * time.Second
)

type PendingAnswerStore interface {
	PendingAnswerSource
	AddPendingAnswer(context.Context, types.PendingAnswer) error
	GetPendingAnswer(ctx context.Context, deliveryID string) (types.PendingAnswer, error)
	MarkAnswerForwarded(ctx context.Context, deliveryID string) error
	AlertStore
}

var _ PendingAnswerStore = (*store.Store)(nil)

type retryState struct {
	next    time.Time
	delay   time.Duration
	message string
}

// AnswerRelay pushes durable home-side answers and recovers owner-side
// answers by polling remote homes. The owner's resolver is the idempotency
// boundary for overlapping requests, restarts, and lost acknowledgements.
type AnswerRelay struct {
	client    *Client
	outbox    PendingAnswerStore
	resolver  DecisionResolver
	clock     types.Clock
	forwardMu sync.Mutex
	retries   map[string]retryState
}

func NewAnswerRelay(client *Client, outbox PendingAnswerStore, resolver DecisionResolver, clock types.Clock) *AnswerRelay {
	if clock == nil {
		clock = types.RealClock{}
	}
	return &AnswerRelay{
		client: client, outbox: outbox, resolver: resolver, clock: clock,
		retries: make(map[string]retryState),
	}
}

// RecordRemoteAnswer is called by the home after the surface answer token has
// been validated locally. Persist before attempting the network request.
func (a *AnswerRelay) RecordRemoteAnswer(ctx context.Context, answer types.PendingAnswer) (string, error) {
	if a.outbox == nil {
		return "", errors.New("pending answer store unavailable")
	}
	if err := validateAnswer(answer.OwnerNode, answer); err != nil {
		return "", err
	}
	if answer.OwnerNode == a.client.local {
		return "", errors.New("remote answer requires a remote owner")
	}
	answer.RecordedAt, answer.ForwardedAt = a.clock.Now().UTC(), nil
	if err := a.outbox.AddPendingAnswer(ctx, answer); err != nil {
		return "", err
	}
	return a.forward(ctx, answer.DeliveryID)
}

// Serialize a delivery's outbox updates with the matching alert. A scan can
// race an immediate push, so reload the durable row before taking action.
func (a *AnswerRelay) forward(ctx context.Context, deliveryID string) (string, error) {
	a.forwardMu.Lock()
	defer a.forwardMu.Unlock()

	answer, err := a.outbox.GetPendingAnswer(ctx, deliveryID)
	if err != nil {
		return "", err
	}
	if answer.ForwardedAt != nil {
		delete(a.retries, deliveryID)
		return "recorded", nil
	}
	now := a.clock.Now()
	retry := a.retries[deliveryID]
	if !now.Before(retry.next) {
		ack, err := a.push(ctx, answer)
		if err == nil {
			if err := a.markForwarded(ctx, answer); err != nil {
				return "recorded; owner acknowledged", err
			}
			if ack.Message != "" {
				return ack.Message, nil
			}
			return "recorded", nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if errors.Is(err, types.ErrPermanent) || errors.Is(err, types.ErrRejected) {
			if err := a.outbox.OpenAlert(ctx, types.AlertRecord{
				ID: "answer_rejected:" + deliveryID, Condition: "answer_rejected", RepeatH: 6,
				ObjectIDs: []string{answer.OwnerNode, answer.EscalationID, answer.DeliveryID},
			}); err != nil {
				return "", err
			}
			if err := a.outbox.MarkAnswerForwarded(ctx, deliveryID); err != nil {
				return "", err
			}
			delete(a.retries, deliveryID)
			return "recorded; owner rejected the answer", nil
		}
		delay := min(5*time.Minute, max(answerTick, retry.delay*2))
		retry = retryState{
			next:    a.clock.Now().Add(delay),
			delay:   delay,
			message: a.queuedMessage(answer.OwnerNode, err),
		}
		a.retries[deliveryID] = retry
	}
	if a.clock.Now().Sub(answer.RecordedAt) >= offlineAlertAfter {
		err = a.outbox.OpenAlert(ctx, types.AlertRecord{
			ID: offlineAlertID(answer), Condition: AlertOwnerOffline, RepeatH: 6,
			ObjectIDs: []string{answer.OwnerNode, answer.EscalationID, answer.DeliveryID},
		})
	}
	return retry.message, err
}

func (a *AnswerRelay) queuedMessage(owner string, err error) string {
	var status *responseError
	if errors.As(err, &status) && status.status < 500 {
		return fmt.Sprintf("recorded; owner %s did not accept the answer — will retry", owner)
	}
	return fmt.Sprintf("recorded; owner %s offline — will apply on return", owner)
}

func (a *AnswerRelay) push(ctx context.Context, answer types.PendingAnswer) (decisionAck, error) {
	query, cancel := context.WithTimeout(ctx, peerQueryTimeout)
	defer cancel()
	var ack decisionAck
	err := a.client.request(query, answer.OwnerNode, http.MethodPost, "/v1/decide", answer, &ack)
	if err == nil && !ack.OK {
		err = errors.New("owner did not acknowledge answer")
	}
	return ack, err
}

func (a *AnswerRelay) markForwarded(ctx context.Context, answer types.PendingAnswer) error {
	if err := a.outbox.ClearAlert(ctx, offlineAlertID(answer)); err != nil {
		return err
	}
	if err := a.outbox.MarkAnswerForwarded(ctx, answer.DeliveryID); err != nil {
		return err
	}
	delete(a.retries, answer.DeliveryID)
	return nil
}

func offlineAlertID(answer types.PendingAnswer) string {
	return AlertOwnerOffline + ":" + answer.DeliveryID
}

// RetryPendingAnswers scans the durable outbox; backoff is in memory so a
// restart immediately retries outstanding answers. Alert timing survives it.
func (a *AnswerRelay) RetryPendingAnswers(ctx context.Context) error {
	if a.outbox == nil {
		return nil
	}
	answers, err := a.outbox.ListPendingAnswers(ctx, "")
	if err != nil {
		return err
	}
	var errs []error
	for _, answer := range answers {
		if ctx.Err() != nil {
			break
		}
		_, err := a.forward(ctx, answer.DeliveryID)
		errs = append(errs, err)
	}
	return errors.Join(append(errs, ctx.Err())...)
}

// PullPendingAnswers recovers answers on startup or tick. GET leaves the home
// outbox intact. A later push confirms the durable owner result to the home.
func (a *AnswerRelay) PullPendingAnswers(ctx context.Context) error {
	if a.resolver == nil {
		return nil
	}
	names := a.client.names()
	errs := make([]error, len(names))
	fanOut(names, func(i int, home string) {
		query, cancel := context.WithTimeout(ctx, peerQueryTimeout)
		var answers []types.PendingAnswer
		path := "/v1/pending-answers?owner=" + url.QueryEscape(a.client.local)
		err := a.client.request(query, home, http.MethodGet, path, nil, &answers)
		cancel()
		if err != nil {
			// Pull is opportunistic. Homes hold their own durable outboxes.
			return
		}
		var failures []error
		for _, answer := range answers {
			if ctx.Err() != nil {
				break
			}
			_, err := applyAnswer(ctx, home, a.client.local, a.resolver, answer)
			if err != nil {
				failures = append(failures, fmt.Errorf("answer %q from %q: %w", answer.DeliveryID, home, err))
			}
		}
		errs[i] = errors.Join(failures...)
	})
	return errors.Join(append(errs, ctx.Err())...)
}

// Run retries and pulls immediately and on each tick until cancellation.
func (a *AnswerRelay) Run(ctx context.Context, interval time.Duration, report func(error)) {
	if interval <= 0 {
		interval = answerTick
	}
	runPeriodic(ctx, interval, func(ctx context.Context) error {
		return errors.Join(a.PullPendingAnswers(ctx), a.RetryPendingAnswers(ctx))
	}, report)
}

func validateAnswer(owner string, answer types.PendingAnswer) error {
	if owner == "" || answer.OwnerNode != owner ||
		strings.TrimSpace(answer.DeliveryID) == "" || strings.TrimSpace(answer.EscalationID) == "" ||
		answer.RememberDays < 0 || (answer.RememberDays > 0 && strings.TrimSpace(answer.Remember) == "") ||
		(strings.TrimSpace(answer.Choice) == "" && strings.TrimSpace(answer.Text) == "") {
		return fmt.Errorf("%w: invalid peer answer", types.ErrPermanent)
	}
	return nil
}

func applyAnswer(ctx context.Context, home, owner string, resolver DecisionResolver, answer types.PendingAnswer) (decisionAck, error) {
	if err := validateAnswer(owner, answer); err != nil {
		return decisionAck{}, err
	}
	if resolver == nil {
		return decisionAck{}, errors.New("peer decision resolver unavailable")
	}
	err := resolver.ResolvePeerAnswer(ctx, home, answer)
	if err == nil {
		return decisionAck{OK: true}, nil
	}
	var closed *store.AlreadyClosedError
	if errors.As(err, &closed) {
		ack := decisionAck{OK: true}
		if closed.Closed.DeliveryID != answer.DeliveryID {
			ack.Message = closed.Error()
		}
		return ack, nil
	}
	return decisionAck{}, err
}
