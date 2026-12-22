// Package types defines the shared intake, state, and driver contracts.
package types

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaxIdempotencyKeyChars = 256
	MaxQuestionBytes       = 8 * 1024
	MaxEnvelopeBytes       = 32 * 1024
	DefaultKind            = "decision"
)

// ErrEnvelopeTooLarge identifies intake failures that map to HTTP 413.
var ErrEnvelopeTooLarge = errors.New("envelope too large")

// Envelope is the local intake payload. The intake service checks Project
// against its configuration and scopes IdempotencyKey to the node and project.
type Envelope struct {
	IdempotencyKey  string         `json:"idempotency_key"`
	Project         string         `json:"project"`
	Question        string         `json:"question"`
	Kind            string         `json:"kind,omitempty"`
	Subject         *Subject       `json:"subject,omitempty"`
	SubjectKey      string         `json:"subject_key,omitempty"`
	ExternalRef     string         `json:"external_ref,omitempty"`
	SubjectRef      string         `json:"subject_ref,omitempty"`
	Asker           *Asker         `json:"asker,omitempty"`
	Recommendation  string         `json:"recommendation,omitempty"`
	Default         string         `json:"default,omitempty"`
	Deadline        *time.Time     `json:"deadline,omitempty"`
	Evidence        map[string]any `json:"evidence,omitempty"`
	ClassesClaimed  []string       `json:"classes_claimed,omitempty"`
	P0              bool           `json:"p0,omitempty"`
	Supersedes      string         `json:"supersedes,omitempty"`
	PreferredHandle string         `json:"preferred_handle,omitempty"`
	Callback        *CallbackSpec  `json:"callback,omitempty"`
}

// Subject identifies a work item for surface deduplication and bounce tracking.
type Subject struct {
	Key string `json:"key,omitempty"`
	URL string `json:"url,omitempty"`
}

// Asker identifies the submitter. Kind is agent, member, or cron when supplied.
type Asker struct {
	ID   string `json:"id,omitempty"`
	Kind string `json:"kind,omitempty"`
	Host string `json:"host,omitempty"`
}

const (
	CallbackWait = "wait"
	CallbackExec = "exec"
)

// CallbackSpec selects a wait result or an exec callback. NotifyRouted requests
// an additional informational callback on human delivery.
type CallbackSpec struct {
	Type         string            `json:"type"`
	Preset       string            `json:"preset,omitempty"`
	Argv         []string          `json:"argv,omitempty"`
	Env          map[string]string `json:"env,omitempty"`
	NotifyRouted bool              `json:"notify_routed,omitempty"`
}

// EffectiveKind returns the intake default when Kind was omitted.
func (e Envelope) EffectiveKind() string {
	if e.Kind == "" {
		return DefaultKind
	}
	return e.Kind
}

// DecodeEnvelope enforces the raw body limit, decodes one JSON object, and
// validates the result. Numbers in Evidence retain their full JSON precision.
func DecodeEnvelope(r io.Reader) (Envelope, error) {
	body, err := io.ReadAll(io.LimitReader(r, MaxEnvelopeBytes+1))
	if err != nil {
		return Envelope{}, fmt.Errorf("read envelope: %w", err)
	}
	if len(body) > MaxEnvelopeBytes {
		return Envelope{}, fmt.Errorf("%w: body exceeds %d bytes", ErrEnvelopeTooLarge, MaxEnvelopeBytes)
	}

	var e Envelope
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&e); err != nil {
		return Envelope{}, fmt.Errorf("decode envelope: %w", err)
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return Envelope{}, errors.New("envelope must contain exactly one JSON object")
	}
	if err := e.validateFields(); err != nil {
		return Envelope{}, err
	}
	return e, nil
}

// UnmarshalJSON preserves numeric evidence when reading stored envelopes or
// receiving a driver request, as well as at intake.
func (e *Envelope) UnmarshalJSON(data []byte) error {
	type wireEnvelope Envelope
	var wire wireEnvelope
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	dec.DisallowUnknownFields()
	if err := dec.Decode(&wire); err != nil {
		return err
	}
	*e = Envelope(wire)
	return nil
}

// Validate checks the envelope's required fields and encoded size. Use
// DecodeEnvelope on ingress to also enforce the limit on the original bytes.
func (e Envelope) Validate() error {
	if err := e.validateFields(); err != nil {
		return err
	}
	body, err := e.canonicalJSON()
	if err != nil {
		return err
	}
	if len(body) > MaxEnvelopeBytes {
		return fmt.Errorf("%w: body exceeds %d bytes", ErrEnvelopeTooLarge, MaxEnvelopeBytes)
	}
	return nil
}

func (e Envelope) validateFields() error {
	if len(e.Question) > MaxQuestionBytes {
		return fmt.Errorf("%w: question exceeds %d bytes", ErrEnvelopeTooLarge, MaxQuestionBytes)
	}
	if strings.TrimSpace(e.IdempotencyKey) == "" || utf8.RuneCountInString(e.IdempotencyKey) > MaxIdempotencyKeyChars {
		return fmt.Errorf("idempotency_key must contain 1–%d characters", MaxIdempotencyKeyChars)
	}
	if strings.TrimSpace(e.Project) == "" {
		return errors.New("project is required")
	}
	if strings.TrimSpace(e.Question) == "" {
		return errors.New("question is required")
	}
	if e.Deadline != nil {
		_, offset := e.Deadline.Zone()
		if offset != 0 {
			return errors.New("deadline must be UTC")
		}
	}
	if e.Asker != nil {
		switch e.Asker.Kind {
		case "", "agent", "member", "cron":
		default:
			return fmt.Errorf("invalid asker kind %q", e.Asker.Kind)
		}
	}
	if e.Callback != nil {
		switch e.Callback.Type {
		case CallbackWait, CallbackExec:
		default:
			return fmt.Errorf("invalid callback type %q", e.Callback.Type)
		}
	}
	return nil
}

// CanonicalHash returns the lowercase SHA-256 of the compact, deterministically
// encoded envelope. Object-key ordering and JSON whitespace do not affect it.
// Compare hashes only after matching the project and idempotency key.
func (e Envelope) CanonicalHash() (string, error) {
	body, err := e.canonicalJSON()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]), nil
}

// SameQuestion reports whether two envelopes ask the same words, ignoring
// whitespace.
func (e Envelope) SameQuestion(other Envelope) bool {
	return normalizeSpace(e.Question) == normalizeSpace(other.Question)
}

// FactFingerprint hashes everything that could change the decision or who
// hears about it. It omits only submission details: the key, the supersedes
// pointer, the agent's advisory deadline and the ID of the comment that
// carried the ask.
func (e Envelope) FactFingerprint() (string, error) {
	e.IdempotencyKey, e.Supersedes, e.Deadline = "", "", nil
	e.Question, e.Kind = normalizeSpace(e.Question), e.EffectiveKind()
	e.Evidence = maps.Clone(e.Evidence)
	delete(e.Evidence, "multica_comment")
	return e.CanonicalHash()
}

func normalizeSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

func (e Envelope) canonicalJSON() ([]byte, error) {
	if e.Deadline != nil {
		utc := e.Deadline.UTC()
		e.Deadline = &utc
	}
	body, err := json.Marshal(e)
	if err != nil {
		return nil, fmt.Errorf("encode envelope: %w", err)
	}
	var value any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&value); err != nil {
		return nil, fmt.Errorf("decode canonical envelope: %w", err)
	}
	var encoded bytes.Buffer
	enc := json.NewEncoder(&encoded)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, fmt.Errorf("encode envelope: %w", err)
	}
	return bytes.TrimSuffix(encoded.Bytes(), []byte("\n")), nil
}
