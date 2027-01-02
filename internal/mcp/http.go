package mcp

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

type remoteWorker struct{ Client }

func (c remoteWorker) Submit(ctx context.Context, envelope types.Envelope) (types.Escalation, bool, error) {
	// Only the operator's configured route may select a token-bearing surface.
	envelope.PreferredHandle = ""
	// A path would name a file on this host, not on the worker's.
	if err := envelope.RejectAttachmentPaths(); err != nil {
		return types.Escalation{}, false, err
	}
	return c.Client.Submit(ctx, envelope)
}

// NewHTTPHandler exposes only the worker MCP contract. The operator API and
// inbox stay on the daemon's host; this handler is not a reverse proxy to them.
// Terminate HTTPS at a trusted proxy on the same host as this loopback listener.
func NewHTTPHandler(client Client, version, token, origin string) (http.Handler, error) {
	if len(token) < 32 || strings.ContainsAny(token, " \t\r\n") {
		return nil, errors.New("MCP bearer token must contain at least 32 non-whitespace bytes")
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("MCP origin must be an HTTPS origin without a path, query or credentials")
	}
	client = remoteWorker{client}
	active := make(chan struct{}, 8)
	expected := sha256.Sum256([]byte("Bearer " + token))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		provided := sha256.Sum256([]byte(r.Header.Get("Authorization")))
		if subtle.ConstantTimeCompare(provided[:], expected[:]) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="acdm-worker"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if value := r.Header.Get("Origin"); value != "" && value != origin {
			http.Error(w, "invalid origin", http.StatusForbidden)
			return
		}
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		// This is stateless Streamable HTTP: POST replies are JSON, not SSE.
		// There is no server-initiated event stream or session to delete.
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		select {
		case active <- struct{}{}:
			defer func() { <-active }()
		default:
			w.Header().Set("Retry-After", "1")
			http.Error(w, "too many concurrent requests", http.StatusTooManyRequests)
			return
		}
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" {
			http.Error(w, "expected application/json", http.StatusUnsupportedMediaType)
			return
		}
		if protocol := r.Header.Get("MCP-Protocol-Version"); protocol != "" && protocol != "2024-11-05" && protocol != "2025-03-26" && protocol != "2025-06-18" {
			http.Error(w, "unsupported MCP protocol version", http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxMessageBytes))
		if err != nil {
			var limit *http.MaxBytesError
			if errors.As(err, &limit) {
				http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
			} else {
				http.Error(w, "cannot read request", http.StatusBadRequest)
			}
			return
		}
		result := dispatch(r.Context(), body, client, version)
		if result == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		// Use the same dispatcher and minimal result projection as stdio.
		// In particular, callbacks are stripped and answer tokens never leave.
		_ = json.NewEncoder(w).Encode(result)
	}), nil
}
