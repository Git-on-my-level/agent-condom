package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

// IntakeOptions configures the handler for asks from other hosts.
type IntakeOptions struct {
	Token        string
	Version      string
	MaxBodyBytes int64 // Zero uses types.MaxIntakeBytes.
}

// IntakeHealth is the authenticated liveness response.
type IntakeHealth struct {
	OK      bool   `json:"ok"`
	Version string `json:"version"`
}

// intakeResult is an escalation, with whether this request created it.
type intakeResult struct {
	types.Escalation
	Created bool `json:"created"`
}

// NewIntakeHandler exposes only submission and status to bearer-token holders.
// The operator API has no login and is never reachable from here.
func NewIntakeHandler(service Service, opts IntakeOptions) (http.Handler, error) {
	if len(opts.Token) < 32 || strings.ContainsFunc(opts.Token, unicode.IsSpace) {
		return nil, errors.New("HTTP intake bearer token must contain at least 32 non-whitespace bytes")
	}
	maxBody := cmp.Or(opts.MaxBodyBytes, types.MaxIntakeBytes)
	remote := remoteIntake{service}
	h := handler{service: remote}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/ask", func(w http.ResponseWriter, r *http.Request) {
		envelope, err := types.DecodeEnvelope(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			respond(w, 0, nil, fmt.Errorf("%w: %w", ErrInvalid, err))
			return
		}
		result, created, err := remote.Submit(r.Context(), envelope)
		status := http.StatusAccepted
		if result.State == types.StateClosed {
			status = http.StatusOK
		}
		respond(w, status, intakeResult{result, created}, err)
	})
	mux.HandleFunc("GET /v1/ask/{id}", h.get)
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, IntakeHealth{OK: true, Version: opts.Version})
	})

	// Comparing digests keeps the token's length out of the timing too.
	expected := sha256.Sum256([]byte(opts.Token))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		provided := sha256.Sum256([]byte(token))
		if subtle.ConstantTimeCompare(provided[:], expected[:]) != 1 || !strings.EqualFold(scheme, "Bearer") {
			w.Header().Set("WWW-Authenticate", `Bearer realm="acdm-intake"`)
			writeJSON(w, http.StatusUnauthorized, errorBody{Error: "unauthorized"})
			return
		}
		mux.ServeHTTP(w, r)
	}), nil
}

// remoteIntake narrows Service for callers on other hosts. The token lets them
// ask, not run commands, read files or pick a human surface on this node.
type remoteIntake struct{ Service }

func (s remoteIntake) Submit(ctx context.Context, e types.Envelope) (types.Escalation, bool, error) {
	if c := e.Callback; c != nil && (len(c.Argv) > 0 || len(c.Env) > 0) {
		return types.Escalation{}, false, fmt.Errorf("%w: remote asks cannot set callback argv or env; name a preset configured on the node", ErrInvalid)
	}
	if e.PreferredHandle != "" {
		return types.Escalation{}, false, fmt.Errorf("%w: remote asks cannot set preferred_handle", ErrInvalid)
	}
	if err := e.RejectAttachmentPaths(); err != nil {
		return types.Escalation{}, false, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	result, created, err := s.Service.Submit(ctx, e)
	return withoutCallbackSecrets(result), created, err
}

func (s remoteIntake) Get(ctx context.Context, id string) (types.Escalation, error) {
	result, err := s.Service.Get(ctx, id)
	return withoutCallbackSecrets(result), err
}

// withoutCallbackSecrets drops the command and environment that a local asker
// may have stored with the ask.
func withoutCallbackSecrets(e types.Escalation) types.Escalation {
	if c := e.Envelope.Callback; c != nil {
		e.Envelope.Callback = &types.CallbackSpec{Type: c.Type, Preset: c.Preset, NotifyRouted: c.NotifyRouted}
	}
	return e
}
