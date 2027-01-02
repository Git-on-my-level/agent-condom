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
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaxIdempotencyKeyChars = 256
	MaxQuestionBytes       = 8 * 1024
	// MaxEnvelopeBytes bounds everything except Visuals, which reach the human
	// surface but never the judge and so have their own budget.
	MaxEnvelopeBytes = 32 * 1024
	MaxVisualsBytes  = 192 * 1024
	// MaxIntakeBytes bounds the raw JSON read for one envelope.
	MaxIntakeBytes = 256 * 1024
	MaxAttachments = 20
	DefaultKind    = "decision"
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

	// ApprovalRequirement names an independent rule requiring a fresh human
	// decision. Its presence requests stricter routing, never authorization.
	ApprovalRequirement string `json:"approval_requirement,omitempty"`

	// Rich context for surfaces that can show it. Others ignore these fields.
	Attachments    []Attachment      `json:"attachments,omitempty"`
	DashboardLinks []DashboardLink   `json:"dashboard_links,omitempty"`
	Visuals        []json.RawMessage `json:"visuals,omitempty"` // Report panel objects, passed through as is.
	Items          []ChecklistItem   `json:"items,omitempty"`
}

// Attachment is an image shown with the ask. ID names an image the surface
// already holds. Path names a file on the channel's node to upload first.
type Attachment struct {
	Path    string `json:"path,omitempty"`
	ID      string `json:"id,omitempty"`
	Caption string `json:"caption,omitempty"`
	Role    string `json:"role,omitempty"`
}

// DashboardLink points at a dashboard, or one panel or entity within it.
type DashboardLink struct {
	Workspace string `json:"workspace,omitempty"`
	Slug      string `json:"slug"`
	Label     string `json:"label,omitempty"`
	PanelID   string `json:"panel_id,omitempty"`
	Entity    string `json:"entity,omitempty"`
}

// ChecklistItem is one line of an ask that gets a verdict per item.
type ChecklistItem struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Detail      string `json:"detail,omitempty"`
	Consequence string `json:"consequence,omitempty"`
	Recommended bool   `json:"recommended,omitempty"`
}

// ResolveAttachmentPaths makes relative attachment paths absolute. Submitting
// clients call it because the node runs in a different working directory.
func (e *Envelope) ResolveAttachmentPaths() error {
	for i, a := range e.Attachments {
		if a.ID != "" || a.Path == "" {
			continue
		}
		path, err := filepath.Abs(a.Path)
		if err != nil {
			return fmt.Errorf("attachments[%d]: %w", i, err)
		}
		e.Attachments[i].Path = path
	}
	return nil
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
	body, err := io.ReadAll(io.LimitReader(r, MaxIntakeBytes+1))
	if err != nil {
		return Envelope{}, fmt.Errorf("read envelope: %w", err)
	}
	if len(body) > MaxIntakeBytes {
		return Envelope{}, fmt.Errorf("%w: body exceeds %d bytes", ErrEnvelopeTooLarge, MaxIntakeBytes)
	}

	var e Envelope
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&e); err != nil {
		return Envelope{}, fmt.Errorf("decode envelope: %w", err)
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return Envelope{}, errors.New("envelope must contain exactly one JSON object")
	}
	if len(body)-e.visualsBytes() > MaxEnvelopeBytes {
		return Envelope{}, fmt.Errorf("%w: body without visuals exceeds %d bytes", ErrEnvelopeTooLarge, MaxEnvelopeBytes)
	}
	if err := e.validateFields(); err != nil {
		return Envelope{}, err
	}
	return e, nil
}

// RejectAttachmentPaths refuses local files in an ask from another host, where
// a path would read from the node's disk instead of the caller's.
func (e Envelope) RejectAttachmentPaths() error {
	for i, a := range e.Attachments {
		if strings.TrimSpace(a.ID) == "" || strings.TrimSpace(a.Path) != "" {
			return fmt.Errorf("attachments[%d]: remote asks cannot attach local files; upload the image and pass its id", i)
		}
	}
	return nil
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
	e.Visuals = nil // Bounded separately by validateFields.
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
	if e.ApprovalRequirement != "" && (strings.TrimSpace(e.ApprovalRequirement) == "" || len(e.ApprovalRequirement) > MaxQuestionBytes) {
		return fmt.Errorf("approval_requirement must contain 1–%d bytes naming the independent human approval requirement", MaxQuestionBytes)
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
	return e.validateRich()
}

func (e Envelope) validateRich() error {
	if len(e.Attachments) > MaxAttachments {
		return fmt.Errorf("attachments must contain at most %d entries", MaxAttachments)
	}
	for i, a := range e.Attachments {
		if strings.TrimSpace(a.Path) == "" && strings.TrimSpace(a.ID) == "" {
			return fmt.Errorf("attachments[%d] needs a path or an id", i)
		}
	}
	for i, link := range e.DashboardLinks {
		if strings.TrimSpace(link.Slug) == "" {
			return fmt.Errorf("dashboard_links[%d].slug is required", i)
		}
	}
	if e.visualsBytes() > MaxVisualsBytes {
		return fmt.Errorf("%w: visuals exceed %d bytes", ErrEnvelopeTooLarge, MaxVisualsBytes)
	}
	for i, visual := range e.Visuals {
		if !bytes.HasPrefix(bytes.TrimSpace(visual), []byte("{")) || !json.Valid(visual) {
			return fmt.Errorf("visuals[%d] must be a JSON object", i)
		}
	}
	seen := make(map[string]bool, len(e.Items))
	for i, item := range e.Items {
		// Verdicts are keyed by ID, so an ambiguous ID loses an answer.
		if strings.TrimSpace(item.ID) == "" || strings.TrimSpace(item.Label) == "" {
			return fmt.Errorf("items[%d] needs an id and a label", i)
		}
		if seen[item.ID] {
			return fmt.Errorf("items[%d]: duplicate id %q", i, item.ID)
		}
		seen[item.ID] = true
	}
	return nil
}

func (e Envelope) visualsBytes() int {
	total := 0
	for _, visual := range e.Visuals {
		total += len(visual)
	}
	return total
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
