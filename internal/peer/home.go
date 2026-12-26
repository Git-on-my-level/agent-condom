package peer

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/driver"
	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

// HomeStateStore holds local surface receipts in the existing SQLite KV
// store. Remote receipts have no foreign escalation row on the home node.
type HomeStateStore interface {
	GetKV(context.Context, string) (string, error)
	SetKV(ctx context.Context, key, value string) error
	SentSince(ctx context.Context, channel string, since time.Time, excludeDeliveryID string) (int, error)
}

type homeReceipt struct {
	Owner        string
	Escalation   string
	Subject      string
	TokenHash    string
	Notification bool
	Attempted    time.Time
	Result       types.DeliverResponse
}

type homeChannel struct {
	driver types.Driver
	config config.ChannelConfig
	mu     sync.Mutex
}

// HomeDispatch wraps ordinary local drivers with peer delivery admission and
// durable token handling. Share one dispatch per home, under the store lock.
type HomeDispatch struct {
	node     string
	clock    types.Clock
	state    HomeStateStore
	channels map[string]*homeChannel
}

func NewHomeDispatch(node string, channels map[string]config.ChannelConfig, drivers LocalDrivers, state HomeStateStore, clock types.Clock) *HomeDispatch {
	if clock == nil {
		clock = types.RealClock{}
	}
	home := &HomeDispatch{node: node, clock: clock, state: state, channels: make(map[string]*homeChannel)}
	for name, channel := range channels {
		if drivers != nil && state != nil && (channel.Home == node || channel.Home == "*") {
			if local := drivers.LocalDriver(name); local != nil {
				home.channels[name] = &homeChannel{driver: local, config: channel}
			}
		}
	}
	return home
}

func (h *HomeDispatch) LocalDriver(channel string) types.Driver {
	if ch, ok := h.channels[channel]; ok {
		return &homeDriver{home: h, name: channel, channel: ch}
	}
	return nil
}

// LockLocalDelivery serializes local admission and delivery with peer delivery.
func (h *HomeDispatch) LockLocalDelivery(channel string) func() {
	ch := h.channels[channel]
	ch.mu.Lock()
	return ch.mu.Unlock
}

// RemoteSendsSince reads the home receipts owned by remote peers (those without an owner-side row here).
func (h *HomeDispatch) RemoteSendsSince(ctx context.Context, channel string, since time.Time, excludeDeliveryID string) (int, error) {
	receipts, err := h.load(ctx, channel)
	if err != nil {
		return 0, err
	}
	return countRemoteSends(receipts, h.node, since, excludeDeliveryID), nil
}

func countRemoteSends(receipts map[string]homeReceipt, localNode string, since time.Time, excludeDeliveryID string) int {
	count := 0
	for id, receipt := range receipts {
		if id != excludeDeliveryID && !receipt.Notification &&
			receipt.Owner != "" && receipt.Owner != localNode &&
			!receipt.Attempted.Before(since) {
			count++
		}
	}
	return count
}

func (h *HomeDispatch) load(ctx context.Context, channel string) (map[string]homeReceipt, error) {
	receipts := make(map[string]homeReceipt)
	raw, err := h.state.GetKV(ctx, "peer-deliveries:"+channel)
	if errors.Is(err, store.ErrNotFound) {
		return receipts, nil
	}
	if err != nil {
		return nil, err
	}
	err = json.Unmarshal([]byte(raw), &receipts)
	return receipts, err
}

func (h *HomeDispatch) save(ctx context.Context, channel string, receipts map[string]homeReceipt) error {
	raw, err := json.Marshal(receipts)
	if err != nil {
		return err
	}
	return h.state.SetKV(ctx, "peer-deliveries:"+channel, string(raw))
}

// Resolve verifies the home-issued token and queues the remote answer using
// the authenticated owner recorded at delivery time.
func (h *HomeDispatch) Resolve(ctx context.Context, relay *AnswerRelay, escalationID, token string, answer types.PendingAnswer) (string, error) {
	if token == "" || escalationID == "" {
		return "", store.ErrInvalidToken
	}
	digest := sha256.Sum256([]byte(token))
	hash := hex.EncodeToString(digest[:])
	for channel, ch := range h.channels {
		ch.mu.Lock()
		receipts, err := h.load(ctx, channel)
		if err != nil {
			ch.mu.Unlock()
			return "", err
		}
		var matchedID, matchedOwner string
		for id, receipt := range receipts {
			if (answer.DeliveryID == "" || answer.DeliveryID == id) && receipt.Escalation == escalationID &&
				subtle.ConstantTimeCompare([]byte(hash), []byte(receipt.TokenHash)) == 1 {
				matchedID, matchedOwner = id, receipt.Owner
				break
			}
		}
		ch.mu.Unlock()
		if matchedID != "" {
			answer.DeliveryID, answer.OwnerNode, answer.EscalationID, answer.Surface = matchedID, matchedOwner, escalationID, channel
			return relay.RecordRemoteAnswer(ctx, answer)
		}
	}
	return "", store.ErrInvalidToken
}

type homeDriver struct {
	home    *HomeDispatch
	name    string
	channel *homeChannel
}

func (d *homeDriver) Deliver(ctx context.Context, req types.DeliverRequest) (types.DeliverResponse, error) {
	var empty types.DeliverResponse
	owner, ok := AuthenticatedPeer(ctx)
	if !ok || req.DeliveryID == "" || req.EscalationID == "" {
		return empty, types.ErrPermanent
	}
	d.channel.mu.Lock()
	defer d.channel.mu.Unlock()

	receipts, err := d.home.load(ctx, d.name)
	if err != nil {
		return empty, err
	}
	prior, exists := receipts[req.DeliveryID]
	if exists {
		if prior.Owner != owner || prior.Escalation != req.EscalationID {
			return empty, types.ErrPermanent
		}
		switch prior.Result.Status {
		case types.DeliveryDelivered, types.DeliverySettled:
			return prior.Result, nil
		case types.DeliveryWithdrawn:
			return empty, types.ErrPermanent
		}
		recovered, err := d.find(ctx, req.DeliveryID, req.Options, receipts)
		if err != nil {
			return empty, err
		}
		if recovered.Handle != nil && *recovered.Handle != "" {
			return receipts[req.DeliveryID].Result, nil
		}
		if d.home.clock.Now().Sub(prior.Attempted) < 10*time.Minute {
			return empty, types.ErrUncertain
		}
	}
	now := d.home.clock.Now()
	cfg := d.channel.config
	var subject string
	if req.Envelope.Subject != nil {
		subject = req.Envelope.Subject.Key
	}
	req.ExistingHandle = ""
	// An ANX ask cannot accept a second question; never reuse a handle or bypass MaxOpen.
	if cfg.Driver != "anx" {
		var newest time.Time
		for _, receipt := range receipts {
			if !req.Notification && !receipt.Notification && subject != "" && receipt.Owner == owner && receipt.Subject == subject &&
				receipt.Result.Status == types.DeliveryDelivered && receipt.Attempted.After(newest) {
				req.ExistingHandle = receipt.Result.Handle
				newest = receipt.Attempted
			}
		}
	}
	if req.ExistingHandle != "" {
		poll, err := d.channel.driver.Poll(ctx, types.PollRequest{Handles: []string{req.ExistingHandle}, Options: req.Options})
		if err != nil {
			if ctx.Err() != nil {
				return empty, fmt.Errorf("%w: poll active handle: %v", types.ErrTransient, ctx.Err())
			}
		} else {
			state := poll.Results[req.ExistingHandle].State
			if state == types.PollAnswered || state == types.PollDismissed {
				req.ExistingHandle = ""
			}
		}
	}
	if !req.Notification && cfg.MaxPer24H > 0 {
		since := now.Add(-24 * time.Hour)
		sent, err := d.home.state.SentSince(ctx, d.name, since, req.DeliveryID)
		if err != nil {
			return empty, err
		}
		if sent+countRemoteSends(receipts, d.home.node, since, req.DeliveryID) >= cfg.MaxPer24H {
			return types.DeliverResponse{Status: types.DeliveryDeferred, DeferredBy: "max_per_24h"}, nil
		}
	}
	if !req.Notification && cfg.MaxOpen > 0 && !req.Envelope.P0 && req.ExistingHandle == "" {
		count, err := d.OpenCount(ctx, types.OpenCountRequest{Options: req.Options})
		if err != nil {
			// A failed admission read cannot have sent a packet.
			if errors.Is(err, types.ErrUncertain) || errors.Is(err, context.DeadlineExceeded) {
				return empty, fmt.Errorf("%w: open_count: %v", types.ErrTransient, err)
			}
			return empty, err
		}
		if count.Open >= cfg.MaxOpen {
			return types.DeliverResponse{Status: types.DeliveryDeferred, DeferredBy: "max_open"}, nil
		}
	}
	var hash string
	if !req.Notification {
		token, tokenHash, err := store.MintAnswerToken()
		if err != nil {
			return empty, err
		}
		req.AnswerToken, hash = token, tokenHash
	}
	req.Envelope.PreferredHandle = ""
	// Inbox and ANX render req.Notice directly; pre-appending here would
	// duplicate notices in inbox and skip project packet templates.
	if cfg.Driver == "exec" || cfg.Driver == "t3" || (req.Notice != "" && cfg.Driver != "inbox" && cfg.Driver != "anx") {
		packet, err := driver.RenderPacket(req)
		if err != nil {
			return empty, err
		}
		req.RenderedPacket = packet
		if req.Notice != "" {
			req.RenderedPacket += "\n\n" + req.Notice
			options := make(map[string]any, len(req.Options)+1)
			maps.Copy(options, req.Options)
			options["packet_template"] = ""
			req.Options = options
		}
	}
	if cfg.Driver == "t3" {
		// Only the recorded same-owner handle may select a thread. T3
		// otherwise falls back to matching a subject URL or thread title.
		req.Envelope.Subject = nil
		options := make(map[string]any, len(req.Options)+1)
		maps.Copy(options, req.Options)
		options["packet_template"] = ""
		req.Options = options
	}
	// The home clamps the human window; the proxy cannot see this channel's TTL.
	req.HumanBy = cfg.HumanBy(req.Envelope.Deadline, now)
	receipt := homeReceipt{Owner: owner, Escalation: req.EscalationID, Subject: subject, TokenHash: hash, Attempted: now, Notification: req.Notification}
	receipts[req.DeliveryID] = receipt
	if err := d.home.save(ctx, d.name, receipts); err != nil {
		return empty, err
	}
	out, err := d.channel.driver.Deliver(ctx, req)
	switch {
	case errors.Is(err, types.ErrUncertain), ctx.Err() != nil:
		return empty, errors.Join(types.ErrUncertain, err, ctx.Err())
	case err != nil, out.Status == types.DeliveryDeferred:
		if exists {
			receipts[req.DeliveryID] = prior
		} else {
			delete(receipts, req.DeliveryID)
		}
	case out.Status == types.DeliverySettled, out.Status == types.DeliveryDelivered && out.Handle != "":
		receipt.Result = out
		receipts[req.DeliveryID] = receipt
	default:
		return empty, types.ErrUncertain
	}
	if saveErr := d.home.save(ctx, d.name, receipts); saveErr != nil {
		return empty, fmt.Errorf("%w: %w", types.ErrUncertain, saveErr)
	}
	return out, err
}

func (d *homeDriver) Find(ctx context.Context, req types.FindRequest) (types.FindResponse, error) {
	d.channel.mu.Lock()
	defer d.channel.mu.Unlock()
	receipts, err := d.home.load(ctx, d.name)
	if err != nil {
		return types.FindResponse{}, err
	}
	return d.find(ctx, req.DeliveryID, req.Options, receipts)
}

func (d *homeDriver) find(ctx context.Context, id string, options map[string]any, receipts map[string]homeReceipt) (types.FindResponse, error) {
	owner, _ := AuthenticatedPeer(ctx)
	receipt, ok := receipts[id]
	if !ok || receipt.Owner != owner {
		return types.FindResponse{}, nil
	}
	if receipt.Result.Status == types.DeliveryDelivered {
		return types.FindResponse{Handle: &receipt.Result.Handle}, nil
	}
	if receipt.Result.Status == types.DeliveryWithdrawn {
		return types.FindResponse{}, nil
	}
	out, err := d.channel.driver.Find(ctx, types.FindRequest{DeliveryID: id, Options: options})
	if err != nil || out.Handle == nil || *out.Handle == "" {
		return types.FindResponse{}, err
	}
	receipt.Result = types.DeliverResponse{Status: types.DeliveryDelivered, Handle: *out.Handle}
	receipts[id] = receipt
	return out, d.home.save(ctx, d.name, receipts)
}

func (d *homeDriver) Withdraw(ctx context.Context, req types.WithdrawRequest) error {
	owner, _ := AuthenticatedPeer(ctx)
	d.channel.mu.Lock()
	defer d.channel.mu.Unlock()
	receipts, err := d.home.load(ctx, d.name)
	if err != nil {
		return err
	}
	allowed := false
	for id, receipt := range receipts {
		if receipt.Owner == owner && req.Handle != "" && receipt.Result.Handle == req.Handle &&
			receipt.Result.Status == types.DeliveryDelivered {
			allowed = true
			receipt.Result.Status = types.DeliveryWithdrawn
			receipt.TokenHash = ""
			receipts[id] = receipt
		}
	}
	if !allowed {
		return nil
	}
	if err := d.channel.driver.Withdraw(ctx, req); err != nil {
		return err
	}
	return d.home.save(ctx, d.name, receipts)
}

func (d *homeDriver) OpenCount(ctx context.Context, req types.OpenCountRequest) (types.OpenCountResponse, error) {
	return d.channel.driver.OpenCount(ctx, req)
}

func (d *homeDriver) Poll(ctx context.Context, req types.PollRequest) (types.PollResponse, error) {
	owner, _ := AuthenticatedPeer(ctx)
	receipts, err := d.home.load(ctx, d.name)
	if err != nil {
		return types.PollResponse{}, err
	}
	owned := make(map[string]bool)
	for _, receipt := range receipts {
		if receipt.Owner == owner && receipt.Result.Status == types.DeliveryDelivered {
			owned[receipt.Result.Handle] = true
		}
	}
	handles := make([]string, 0, len(req.Handles))
	for _, handle := range req.Handles {
		if owned[handle] {
			handles = append(handles, handle)
		}
	}
	if len(handles) == 0 {
		return types.PollResponse{Results: make(map[string]types.PollResult)}, nil
	}
	req.Handles = handles
	return d.channel.driver.Poll(ctx, req)
}
