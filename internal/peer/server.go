package peer

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"sort"
	"strings"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const maxRequestBytes = 1 << 20

// LocalDrivers looks up an ordinary local surface driver for NewHomeDispatch.
type LocalDrivers interface {
	LocalDriver(channel string) types.Driver
}

type StatusSource interface {
	Status(context.Context) (types.PeerStatus, error)
}

type PendingAnswerSource interface {
	ListPendingAnswers(ctx context.Context, owner string) ([]types.PendingAnswer, error)
}

// DecisionResolver verifies that the delivery belongs to the authenticated
// home and atomically applies the first answer. Repeated or competing
// decisions must return nil or *store.AlreadyClosedError after durable closure.
type DecisionResolver interface {
	ResolvePeerAnswer(ctx context.Context, home string, answer types.PendingAnswer) error
}

type ServerOptions struct {
	Node       string
	Version    string
	ConfigHash string
	Channels   map[string]config.ChannelConfig
	Projects   map[string]config.ProjectConfig
	Pins       *Pins
	Drivers    *HomeDispatch
	Status     StatusSource
	Pending    PendingAnswerSource
	Resolver   DecisionResolver
}

type server struct {
	ServerOptions
	homed map[string]config.ChannelConfig
}

// NewServer serves the peer API. Install the handler on a listener using
// Pins.ServerTLS so the handshake requires proof of the pinned private key.
func NewServer(opts ServerOptions) http.Handler {
	s := &server{ServerOptions: opts, homed: make(map[string]config.ChannelConfig)}
	for name, cfg := range opts.Channels {
		if cfg.Home == opts.Node || cfg.Home == "*" {
			s.homed[name] = cfg
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", s.health)
	mux.HandleFunc("GET /v1/status", s.status)
	mux.HandleFunc("POST /v1/driver/{channel}/{verb}", s.driver)
	mux.HandleFunc("POST /v1/decide", s.decide)
	mux.HandleFunc("GET /v1/pending-answers", s.pending)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if opts.Pins == nil || r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			writeError(w, http.StatusUnauthorized, "peer_certificate_required")
			return
		}
		name, err := opts.Pins.PeerName(r.TLS.PeerCertificates[0])
		if err != nil {
			writeError(w, http.StatusUnauthorized, "unknown_peer")
			return
		}
		mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), peerNameKey{}, name)))
	})
}

type peerNameKey struct{}

// AuthenticatedPeer returns the configured identity for a peer request.
func AuthenticatedPeer(ctx context.Context) (string, bool) {
	name, ok := ctx.Value(peerNameKey{}).(string)
	return name, ok
}

func (s *server) health(w http.ResponseWriter, _ *http.Request) {
	channels := make([]string, 0, len(s.homed))
	for name := range s.homed {
		channels = append(channels, name)
	}
	sort.Strings(channels)
	writeJSON(w, http.StatusOK, types.PeerHealth{
		Node: s.Node, Version: s.Version, ConfigHash: s.ConfigHash, ChannelsHomed: channels, OK: true,
	})
}

func (s *server) status(w http.ResponseWriter, r *http.Request) {
	if s.Status == nil {
		writeError(w, http.StatusServiceUnavailable, "status_unavailable")
		return
	}
	status, err := s.Status.Status(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "status_unavailable")
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *server) driver(w http.ResponseWriter, r *http.Request) {
	channel := r.PathValue("channel")
	cfg, ok := s.homed[channel]
	if !ok {
		writeError(w, http.StatusNotFound, "unknown_channel")
		return
	}
	var driver types.Driver
	if s.Drivers != nil {
		driver = s.Drivers.LocalDriver(channel)
	}
	if driver == nil {
		writeError(w, http.StatusServiceUnavailable, "driver_unavailable")
		return
	}
	switch r.PathValue("verb") {
	case "deliver":
		dispatch(w, r, func(ctx context.Context, req types.DeliverRequest) (types.DeliverResponse, error) {
			if req.AnswerToken != "" {
				req.RenderedPacket = strings.ReplaceAll(req.RenderedPacket, req.AnswerToken, "")
			}
			req.AnswerToken = ""
			req.Options = maps.Clone(cfg.Options)
			if template := s.Projects[req.Envelope.Project].PacketTemplate; template != "" {
				if _, set := req.Options["packet_template"]; !set {
					if req.Options == nil {
						req.Options = make(map[string]any)
					}
					req.Options["packet_template"] = template
				}
			}
			return driver.Deliver(ctx, req)
		})
	case "find":
		dispatch(w, r, func(ctx context.Context, req types.FindRequest) (types.FindResponse, error) {
			subject, _ := req.Options["subject_key"].(string)
			req.Options = maps.Clone(cfg.Options)
			if subject != "" {
				if req.Options == nil {
					req.Options = make(map[string]any)
				}
				req.Options["subject_key"] = subject
			}
			return driver.Find(ctx, req)
		})
	case "withdraw":
		dispatch(w, r, func(ctx context.Context, req types.WithdrawRequest) (types.WithdrawResponse, error) {
			req.Options = maps.Clone(cfg.Options)
			err := driver.Withdraw(ctx, req)
			return types.WithdrawResponse{OK: err == nil}, err
		})
	case "open_count":
		dispatch(w, r, func(ctx context.Context, req types.OpenCountRequest) (types.OpenCountResponse, error) {
			req.Options = maps.Clone(cfg.Options)
			return driver.OpenCount(ctx, req)
		})
	case "poll":
		dispatch(w, r, func(ctx context.Context, req types.PollRequest) (types.PollResponse, error) {
			req.Options = maps.Clone(cfg.Options)
			return driver.Poll(ctx, req)
		})
	default:
		writeError(w, http.StatusNotFound, "unknown_verb")
	}
}

func dispatch[Request, Response any](w http.ResponseWriter, r *http.Request, action func(context.Context, Request) (Response, error)) {
	var req *Request
	if !readRequest(w, r, &req) {
		return
	}
	if req == nil {
		writeError(w, http.StatusBadRequest, "invalid_json")
		return
	}
	out, err := action(r.Context(), *req)
	var bounce *types.BounceError
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, out)
	case errors.As(err, &bounce):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "bounce", "missing": bounce.Missing})
	case errors.Is(err, types.ErrRejected):
		writeError(w, http.StatusUnprocessableEntity, "rejected")
	case errors.Is(err, types.ErrPermanent):
		writeError(w, http.StatusUnprocessableEntity, "permanent")
	case errors.Is(err, types.ErrUncertain), errors.Is(err, context.DeadlineExceeded):
		writeError(w, http.StatusGatewayTimeout, "uncertain")
	default:
		writeError(w, http.StatusServiceUnavailable, "transient")
	}
}

type decisionAck struct {
	OK      bool   `json:"ok"`
	Message string `json:"message,omitempty"`
}

func (s *server) decide(w http.ResponseWriter, r *http.Request) {
	var answer types.PendingAnswer
	if !readRequest(w, r, &answer) {
		return
	}
	home, _ := AuthenticatedPeer(r.Context())
	ack, err := applyAnswer(r.Context(), home, s.Node, s.Resolver, answer)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, ack)
	case errors.Is(err, types.ErrPermanent):
		writeError(w, http.StatusUnprocessableEntity, "invalid_answer")
	default:
		writeError(w, http.StatusServiceUnavailable, "decision_unavailable")
	}
}

func (s *server) pending(w http.ResponseWriter, r *http.Request) {
	owner, _ := AuthenticatedPeer(r.Context())
	if r.URL.Query().Get("owner") != owner {
		writeError(w, http.StatusForbidden, "owner_mismatch")
		return
	}
	if s.Pending == nil {
		writeError(w, http.StatusServiceUnavailable, "pending_answers_unavailable")
		return
	}
	answers, err := s.Pending.ListPendingAnswers(r.Context(), owner)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "pending_answers_unavailable")
		return
	}
	if answers == nil {
		answers = []types.PendingAnswer{}
	}
	writeJSON(w, http.StatusOK, answers)
}

func readRequest(w http.ResponseWriter, r *http.Request, value any) bool {
	if err := decodeJSON(http.MaxBytesReader(w, r.Body, maxRequestBytes), value); err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large")
		} else {
			writeError(w, http.StatusBadRequest, "invalid_json")
		}
		return false
	}
	return true
}

func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, struct {
		Error string `json:"error"`
	}{code})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
