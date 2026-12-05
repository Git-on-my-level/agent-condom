// Package router selects channels and advances persisted delivery attempts.
// The escalation owner applies answers and owns escalation lifecycle changes.
package router

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/driver"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const recoveryDelay = 10 * time.Minute

// MatchRoute returns the first matching rule. A nil chain indicates no match.
func MatchRoute(rules []config.Route, envelope types.Envelope, urgency types.Urgency) (chain []string, skipJudge bool) {
	for _, rule := range rules {
		if rule.Kind != "" && rule.Kind != envelope.EffectiveKind() ||
			rule.Urgency != "" && rule.Urgency != urgency ||
			rule.P0 != nil && *rule.P0 != envelope.P0 {
			continue
		}
		return slices.Clone(rule.Chain), rule.Judge != nil && !*rule.Judge
	}
	return nil, false
}

// Work supplies the escalation, selected chain, and its latest delivery
// checkpoint. Save must retain both recovery fields with the delivery ID.
type Work struct {
	Escalation      types.Escalation
	Judged          types.Judged
	Chain           []string
	SkipJudge       bool
	RenderedPacket  string
	Delivery        types.Delivery
	RecoveryRetried bool
	RecoveryMissAt  *time.Time
}

// Store is implemented by the driving node's durable delivery store. One
// Router serializes delivery work in a node process. Save must atomically
// replace the checkpoint and commit before returning. The saved delivery's
// AnswerTokenHash is required to validate a later resolution.
type Store interface {
	Save(ctx context.Context, work Work) error
	// Ready returns the latest checkpoint per open routing escalation:
	// deferred, failed, or a due pending or uncertain checkpoint. Include
	// deferred rows during cooldown for breaker reporting and failed rows
	// so a restart can resume fallback or the undeliverable alert.
	Ready(ctx context.Context, now time.Time) ([]Work, error)
	// ActiveHandle returns a delivered handle for an active escalation
	// matching channel and subjectKey, or the empty string if none matches.
	ActiveHandle(ctx context.Context, channel, subjectKey string) (string, error)
	// SentSince counts sends on this driving node in the rolling window.
	// History must retain sends after resolution or withdrawal. Include
	// ambiguous attempts conservatively and exclude the current delivery.
	SentSince(ctx context.Context, channel string, since time.Time, excludeDeliveryID string) (int, error)
}

// PeerHealth returns true only for a remote home known to be deaf. Remote
// drivers enforce both caps and deduplication at the home node.
type PeerHealth interface{ Deaf(home string) bool }

// Breaker identifies the queue waiting on a channel. Implementations send
// the alert via the configured alerts chain and key by Channel.
type Breaker struct {
	Channel  string
	Subjects []string
}

type AlertFunc func(context.Context, Breaker) error

// Result records the latest delivery. Exhausted signals that the owner must
// send the undeliverable alert before closing the escalation.
type Result struct {
	Work      Work
	Exhausted bool
}

type Router struct {
	node    string
	cfg     *config.Config
	drivers map[string]types.Driver
	store   Store
	peers   PeerHealth
	clock   types.Clock
	alert   AlertFunc
	mu      sync.Mutex
	alerted map[string]time.Time
}

func New(node string, cfg *config.Config, drivers map[string]types.Driver, store Store, peers PeerHealth, clock types.Clock, alert AlertFunc) *Router {
	if clock == nil {
		clock = types.RealClock{}
	}
	return &Router{node: node, cfg: cfg, drivers: maps.Clone(drivers), store: store, peers: peers,
		clock: clock, alert: alert, alerted: make(map[string]time.Time)}
}

// Route advances a new escalation or a restored checkpoint. Call Tick from
// the owner's worker to resume due retries and drain deferred work.
func (r *Router) Route(ctx context.Context, work Work) (Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	result, err := r.route(ctx, work)
	if err == nil && result.Work.Delivery.Status == types.DeliveryDeferred {
		waiting, loadErr := r.store.Ready(ctx, r.clock.Now())
		if loadErr != nil {
			return result, loadErr
		}
		err = r.breakers(ctx, waiting)
	}
	return result, err
}

func (r *Router) route(ctx context.Context, work Work) (Result, error) {
	env := work.Escalation.Envelope
	if work.Chain == nil {
		work.Chain, work.SkipJudge = MatchRoute(r.cfg.Projects[env.Project].Routes, env, work.Judged.Urgency)
	}
	delivery := &work.Delivery
	now := r.clock.Now()
	if delivery.Status == types.DeliveryDelivered || delivery.Status == types.DeliveryWithdrawn ||
		delivery.Status == types.DeliveryDismissed || (delivery.NextRetryAt != nil && now.Before(*delivery.NextRetryAt)) {
		return Result{Work: work}, nil
	}
	index := delivery.ChainIndex
	if delivery.Status == types.DeliveryFailed {
		index++
	}
	for ; index < len(work.Chain); index++ {
		name := work.Chain[index]
		if delivery.DeliveryID == "" || index != delivery.ChainIndex {
			*delivery = types.Delivery{
				DeliveryID:   fmt.Sprintf("%s:%d", work.Escalation.ID, index),
				EscalationID: work.Escalation.ID, Channel: name, ChainIndex: index,
				Status: types.DeliveryPending, CreatedAt: r.clock.Now(),
			}
			work.RecoveryRetried = false
			work.RecoveryMissAt = nil
		}
		ch, d := r.cfg.Channels[name], r.drivers[name]
		remote := ch.Home != "" && ch.Home != "*" && ch.Home != r.node
		var err error
		if d == nil || (remote && r.peers != nil && r.peers.Deaf(ch.Home)) {
			delivery.Status = types.DeliveryFailed
			delivery.NextRetryAt = nil
			err = r.save(ctx, &work)
		} else {
			err = r.advance(ctx, &work, ch, d, remote)
		}
		if err != nil || delivery.Status != types.DeliveryFailed {
			return Result{Work: work}, err
		}
	}
	return Result{Work: work, Exhausted: true}, nil
}

func (r *Router) advance(ctx context.Context, work *Work, ch config.ChannelConfig, d types.Driver, remote bool) error {
	del := &work.Delivery
	recovering := work.RecoveryMissAt != nil || del.Status == types.DeliveryUncertain ||
		(del.Status == types.DeliveryPending && del.Attempts > 0 && del.NextRetryAt == nil)
	if recovering {
		proceed, err := r.recover(ctx, work, ch, d)
		if err != nil || !proceed {
			return err
		}
	}

	var existing string
	if !remote {
		var err error
		existing, err = r.activeHandle(ctx, work, ch, d)
		if err != nil {
			return err
		}
		if ch.MaxOpen > 0 && !work.Escalation.Envelope.P0 {
			count, err := d.OpenCount(ctx, types.OpenCountRequest{Options: ch.Options})
			if err != nil {
				return r.retry(ctx, work, err, true)
			}
			if count.Open >= ch.MaxOpen && existing == "" {
				return r.deferDelivery(ctx, work)
			}
		}
		if ch.MaxPer24H > 0 {
			sent, err := r.store.SentSince(ctx, del.Channel, r.clock.Now().Add(-24*time.Hour), del.DeliveryID)
			if err != nil {
				return err
			}
			if sent >= ch.MaxPer24H {
				return r.deferDelivery(ctx, work)
			}
		}
	}

	options := maps.Clone(ch.Options)
	if project := r.cfg.Projects[work.Escalation.Envelope.Project]; project.PacketTemplate != "" {
		if options == nil {
			options = make(map[string]any)
		}
		if _, override := options["packet_template"]; !override {
			options["packet_template"] = project.PacketTemplate
		}
	}
	priorHash := del.AnswerTokenHash
	priorMiss := work.RecoveryMissAt
	var token string
	if !remote {
		token, del.AnswerTokenHash = answerToken()
	}
	del.Attempts++
	del.Status = types.DeliveryPending
	del.NextRetryAt = nil
	if recovering {
		work.RecoveryRetried = true
		work.RecoveryMissAt = nil
	}
	if err := r.save(ctx, work); err != nil {
		return err
	}
	req := types.DeliverRequest{
		DeliveryID: del.DeliveryID, EscalationID: del.EscalationID,
		Envelope: work.Escalation.Envelope, Judged: work.Judged, Options: options,
		RenderedPacket: work.RenderedPacket, AnswerToken: token, ExistingHandle: existing,
	}
	if !remote && ch.Driver == "exec" {
		packet, err := driver.RenderPacket(req)
		if err != nil {
			return r.retry(ctx, work, err, false)
		}
		req.RenderedPacket = packet
	}
	out, err := d.Deliver(ctx, req)
	switch {
	case errors.Is(err, types.ErrUncertain), err == nil && (out.Status != types.DeliveryDeferred &&
		(out.Status != types.DeliveryDelivered || out.Handle == "")):
		del.Status = types.DeliveryUncertain
		if err := r.save(ctx, work); err != nil {
			return err
		}
		_, err := r.recover(ctx, work, ch, d)
		return err
	case err != nil:
		return r.retry(ctx, work, err, false)
	case out.Status == types.DeliveryDeferred:
		del.Attempts-- // A deferral means the surface did not attempt a send.
		if recovering {
			// The retry never ran. Keep the original token and cooldown.
			work.RecoveryRetried = false
			work.RecoveryMissAt = priorMiss
			del.AnswerTokenHash = priorHash
		}
		return r.deferDelivery(ctx, work)
	default:
		del.Status, del.Handle, del.URL = types.DeliveryDelivered, out.Handle, out.URL
		return r.save(ctx, work)
	}
}

func answerToken() (plaintext, hash string) {
	var entropy [32]byte
	rand.Read(entropy[:])
	plaintext = hex.EncodeToString(entropy[:])
	digest := sha256.Sum256([]byte(plaintext))
	return plaintext, hex.EncodeToString(digest[:])
}

func (r *Router) activeHandle(ctx context.Context, work *Work, ch config.ChannelConfig, d types.Driver) (string, error) {
	key := subjectKey(work.Escalation.Envelope)
	if key == "" {
		return "", nil
	}
	handle, err := r.store.ActiveHandle(ctx, work.Delivery.Channel, key)
	if err != nil || handle == "" {
		return handle, err
	}
	out, err := d.Poll(ctx, types.PollRequest{Handles: []string{handle}, Options: ch.Options})
	if err != nil {
		// The store still has an active handle. A failed optional poll does
		// not justify creating a duplicate.
		return handle, nil
	}
	state := out.Results[handle].State
	if state == types.PollDismissed || state == types.PollAnswered {
		return "", nil
	}
	return handle, nil
}

func subjectKey(env types.Envelope) string {
	if env.Subject != nil {
		return env.Subject.Key
	}
	return ""
}

func (r *Router) recover(ctx context.Context, work *Work, ch config.ChannelConfig, d types.Driver) (bool, error) {
	del := &work.Delivery
	options := make(map[string]any, len(ch.Options)+1)
	maps.Copy(options, ch.Options)
	options["subject_key"] = subjectKey(work.Escalation.Envelope)
	found, err := d.Find(ctx, types.FindRequest{DeliveryID: del.DeliveryID, Options: options})
	switch {
	case errors.Is(err, types.ErrPermanent):
		del.Status, del.NextRetryAt = types.DeliveryFailed, nil
	case err != nil:
		// Unknown remains unknown. Retry the lookup, without sending.
		del.Status = types.DeliveryUncertain
		next := r.clock.Now().Add(30 * time.Second)
		del.NextRetryAt = &next
		return false, r.save(ctx, work)
	case found.Handle != nil && *found.Handle != "":
		del.Status, del.Handle, del.NextRetryAt = types.DeliveryDelivered, *found.Handle, nil
	case work.RecoveryRetried:
		del.Status, del.NextRetryAt = types.DeliveryFailed, nil
	case work.RecoveryMissAt == nil:
		del.Status = types.DeliveryUncertain
		now := r.clock.Now()
		next := now.Add(recoveryDelay)
		work.RecoveryMissAt, del.NextRetryAt = &now, &next
	case r.clock.Now().Before(work.RecoveryMissAt.Add(recoveryDelay)):
		del.Status = types.DeliveryUncertain
		next := work.RecoveryMissAt.Add(recoveryDelay)
		del.NextRetryAt = &next
	default:
		return true, nil // A prior miss started the cooldown, and it elapsed.
	}
	return false, r.save(ctx, work)
}

func (r *Router) retry(ctx context.Context, work *Work, failure error, countCheck bool) error {
	del := &work.Delivery
	if countCheck {
		del.Attempts++
	}
	del.NextRetryAt = nil
	backoff := [...]time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute}
	if errors.Is(failure, types.ErrPermanent) || del.Attempts > len(backoff) {
		del.Status = types.DeliveryFailed
	} else {
		del.Status = types.DeliveryPending
		next := r.clock.Now().Add(backoff[del.Attempts-1])
		del.NextRetryAt = &next
	}
	return r.save(ctx, work)
}

func (r *Router) deferDelivery(ctx context.Context, work *Work) error {
	work.Delivery.Status = types.DeliveryDeferred
	work.Delivery.NextRetryAt = nil
	return r.save(ctx, work)
}

func (r *Router) save(ctx context.Context, work *Work) error {
	work.Delivery.UpdatedAt = r.clock.Now()
	return r.store.Save(ctx, *work)
}
