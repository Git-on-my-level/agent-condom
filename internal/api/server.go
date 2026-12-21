package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func localAddress(address string) (string, error) {
	if address == "" {
		address = config.DefaultListenLocal
	}
	host, port, err := net.SplitHostPort(address)
	number, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || host != "127.0.0.1" || portErr != nil {
		return "", errors.New("listen_local must be 127.0.0.1 with a numeric port")
	}
	return net.JoinHostPort(host, strconv.FormatUint(number, 10)), nil
}

// ListenLocal binds only to IPv4 loopback.
func ListenLocal(address string) (net.Listener, error) {
	address, err := localAddress(address)
	if err != nil {
		return nil, err
	}
	return net.Listen("tcp4", address)
}

// Serve binds only to IPv4 loopback and shuts down when ctx is canceled.
func Serve(ctx context.Context, address string, service Service) error {
	listener, err := ListenLocal(address)
	if err != nil {
		return err
	}
	return ServeListener(ctx, listener, service)
}

// ServeListener takes ownership of a listener created by ListenLocal.
func ServeListener(ctx context.Context, listener net.Listener, service Service) error {
	if _, err := localAddress(listener.Addr().String()); err != nil {
		_ = listener.Close()
		return err
	}
	return ServeHTTP(ctx, listener, &http.Server{
		Handler:      NewHandler(service),
		WriteTimeout: 40 * time.Second,
	})
}

// ServeHTTP serves on an already bound listener and drains requests at shutdown.
// A TLSConfig selects TLS with certificates supplied by that configuration.
func ServeHTTP(ctx context.Context, listener net.Listener, server *http.Server) error {
	defer listener.Close()
	server.ReadHeaderTimeout = 5 * time.Second
	server.ReadTimeout = 10 * time.Second
	server.IdleTimeout = 60 * time.Second
	server.BaseContext = func(net.Listener) context.Context { return ctx }
	stopped := make(chan error, 1)
	stop := context.AfterFunc(ctx, func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := server.Shutdown(shutdownCtx)
		if err != nil {
			_ = server.Close()
		}
		stopped <- err
	})
	var err error
	if server.TLSConfig != nil {
		err = server.ServeTLS(listener, "", "")
	} else {
		err = server.Serve(listener)
	}
	if !stop() {
		shutdownErr := <-stopped
		if errors.Is(err, http.ErrServerClosed) {
			return shutdownErr
		}
	}
	return err
}

type handler struct{ service Service }

func NewHandler(service Service) http.Handler {
	h := handler{service: service}
	mux := http.NewServeMux()
	if secret := os.Getenv("ACDM_ANX_WAKE_SECRET"); secret != "" {
		if target, ok := service.(interface{ WakeANX() }); ok {
			mux.HandleFunc("POST /v1/anx/wake", anxWake(secret, target.WakeANX))
		}
	}
	mux.HandleFunc("POST /v1/escalations", h.submit)
	mux.HandleFunc("GET /v1/escalations/{id}", h.get)
	mux.HandleFunc("POST /v1/escalations/{id}/withdraw", func(w http.ResponseWriter, r *http.Request) {
		var req WithdrawRequest
		if r.ContentLength != 0 {
			if err := decode(w, r, &req); err != nil {
				respond(w, 0, nil, err)
				return
			}
		}
		err := service.Withdraw(r.Context(), r.PathValue("id"), req.Reason)
		respond(w, http.StatusOK, Health{OK: true}, err)
	})
	mux.HandleFunc("POST /v1/escalations/{id}/cannot-execute", h.cannotExecute)
	mux.HandleFunc("POST /v1/decide", h.decide)
	mux.HandleFunc("GET /v1/rules", func(w http.ResponseWriter, r *http.Request) {
		rules, err := service.ListRules(r.Context())
		if rules == nil {
			rules = []types.Precedent{}
		}
		respond(w, http.StatusOK, rules, err)
	})
	mux.HandleFunc("POST /v1/rules", h.addRule)
	mux.HandleFunc("POST /v1/rules/{id}/expire", action(service.ExpireRule))
	mux.HandleFunc("GET /v1/report", h.report)
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, r *http.Request) {
		status, err := service.Status(r.Context())
		respond(w, http.StatusOK, status, err)
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, Health{OK: true})
	})
	mux.HandleFunc("POST /v1/mode/{project}", h.setMode)
	mux.HandleFunc("POST /v1/callbacks/{id}/retry", action(service.RetryCallback))
	mux.HandleFunc("POST /v1/callbacks/{id}/drop", action(service.DropCallback))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A browser must not use a rebound DNS name or another origin to
		// reach the trusted local interface.
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		origin := r.Header.Get("Origin")
		if host != "127.0.0.1" || (origin != "" && origin != "http://"+r.Host) {
			writeJSON(w, http.StatusForbidden, errorBody{Error: "invalid local origin"})
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

func (h handler) submit(w http.ResponseWriter, r *http.Request) {
	envelope, err := types.DecodeEnvelope(r.Body)
	if err != nil {
		respond(w, 0, nil, fmt.Errorf("%w: %w", ErrInvalid, err))
		return
	}
	result, created, err := h.service.Submit(r.Context(), envelope)
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	respond(w, status, result, err)
}

func (h handler) get(w http.ResponseWriter, r *http.Request) {
	var wait time.Duration
	if query := r.URL.Query().Get("wait"); query != "" {
		seconds, err := strconv.ParseFloat(query, 64)
		if err != nil || math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < 0 {
			respond(w, 0, nil, fmt.Errorf("%w: wait must be nonnegative seconds", ErrInvalid))
			return
		}
		wait = time.Duration(min(seconds, MaxWait.Seconds()) * float64(time.Second))
	}
	ctx := r.Context()
	id := r.PathValue("id")
	current, err := h.service.Get(ctx, id)
	if err != nil || current.State == types.StateClosed || wait == 0 {
		respond(w, http.StatusOK, current, err)
		return
	}

	waitCtx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-waitCtx.Done():
			if ctx.Err() == nil {
				respond(w, http.StatusOK, current, nil)
			}
			return
		case <-ticker.C:
			next, err := h.service.Get(waitCtx, id)
			if waitCtx.Err() != nil {
				continue
			}
			if err != nil || next.State == types.StateClosed {
				respond(w, http.StatusOK, next, err)
				return
			}
			current = next
		}
	}
}

func (h handler) decide(w http.ResponseWriter, r *http.Request) {
	var req DecideRequest
	if err := decode(w, r, &req); err != nil {
		respond(w, 0, nil, err)
		return
	}
	if strings.TrimSpace(req.Token) == "" {
		writeJSON(w, http.StatusUnauthorized, errorBody{Error: "answer token required"})
		return
	}
	if strings.TrimSpace(req.ID) == "" || (strings.TrimSpace(req.Choice) == "" && strings.TrimSpace(req.Text) == "") {
		respond(w, 0, nil, fmt.Errorf("%w: id and choice or text are required", ErrInvalid))
		return
	}
	if req.RememberDays < 0 || (req.RememberDays > 0 && strings.TrimSpace(req.Remember) == "") {
		respond(w, 0, nil, fmt.Errorf("%w: remember_days requires precedent text and must be positive when supplied", ErrInvalid))
		return
	}
	result, err := h.service.Decide(r.Context(), req)
	// Return a fixed message for an invalid credential.
	if errors.Is(err, ErrForbidden) {
		err = ErrForbidden
	}
	respond(w, http.StatusOK, result, err)
}

func (h handler) cannotExecute(w http.ResponseWriter, r *http.Request) {
	var req CannotExecuteRequest
	if err := decode(w, r, &req); err != nil {
		respond(w, 0, nil, err)
		return
	}
	if strings.TrimSpace(req.Reason) == "" {
		respond(w, 0, nil, fmt.Errorf("%w: reason is required", ErrInvalid))
		return
	}
	result, err := h.service.CannotExecute(r.Context(), r.PathValue("id"), req.Reason)
	respond(w, http.StatusOK, result, err)
}

func (h handler) addRule(w http.ResponseWriter, r *http.Request) {
	var req AddRuleRequest
	if err := decode(w, r, &req); err != nil {
		respond(w, 0, nil, err)
		return
	}
	if strings.TrimSpace(req.Project) == "" || strings.TrimSpace(req.RuleText) == "" {
		respond(w, 0, nil, fmt.Errorf("%w: project and rule_text are required", ErrInvalid))
		return
	}
	result, err := h.service.AddRule(r.Context(), req)
	respond(w, http.StatusCreated, result, err)
}

func (h handler) report(w http.ResponseWriter, r *http.Request) {
	date := r.URL.Query().Get("date")
	if date == "" {
		date = time.Now().UTC().Format(time.DateOnly)
	}
	day, err := time.Parse(time.DateOnly, date)
	if err != nil {
		respond(w, 0, nil, fmt.Errorf("%w: date must be YYYY-MM-DD", ErrInvalid))
		return
	}
	result, err := h.service.Report(r.Context(), day)
	respond(w, http.StatusOK, result, err)
}

func (h handler) setMode(w http.ResponseWriter, r *http.Request) {
	var req ModeRequest
	if err := decode(w, r, &req); err != nil {
		respond(w, 0, nil, err)
		return
	}
	switch req.Mode {
	case config.ModeOff, config.ModeShadow, config.ModeLive:
	default:
		respond(w, 0, nil, fmt.Errorf("%w: mode must be off, shadow, or live", ErrInvalid))
		return
	}
	err := h.service.SetMode(r.Context(), r.PathValue("project"), req.Mode)
	respond(w, http.StatusOK, Health{OK: true}, err)
}

func action(run func(context.Context, string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		err := run(r.Context(), r.PathValue("id"))
		respond(w, http.StatusOK, Health{OK: true}, err)
	}
}

func decode(w http.ResponseWriter, r *http.Request, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, types.MaxEnvelopeBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return err
		}
		return fmt.Errorf("%w: expected exactly one JSON object", ErrInvalid)
	}
	return nil
}

type errorBody struct {
	Error string `json:"error"`
}

func respond(w http.ResponseWriter, status int, value any, err error) {
	if err == nil {
		writeJSON(w, status, value)
		return
	}
	var tooLarge *http.MaxBytesError
	message := err.Error()
	switch {
	case errors.Is(err, types.ErrEnvelopeTooLarge), errors.As(err, &tooLarge):
		status = http.StatusRequestEntityTooLarge
	case errors.Is(err, ErrInvalid):
		status = http.StatusBadRequest
	case errors.Is(err, ErrForbidden):
		status = http.StatusForbidden
	case errors.Is(err, ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, ErrIdempotencyConflict):
		status, message = http.StatusConflict, ErrIdempotencyConflict.Error()
	case errors.Is(err, ErrConflict):
		status = http.StatusConflict
	default:
		status, message = http.StatusInternalServerError, "internal server error"
	}
	writeJSON(w, status, errorBody{Error: message})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
