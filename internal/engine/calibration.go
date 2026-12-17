package engine

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const (
	// OverridesFile collects human-labelled corrections in the state dir.
	OverridesFile = "overrides.jsonl"
	// ShadowAuditFile collects sampled auto-answers for later review.
	ShadowAuditFile = "shadow-audit.jsonl"

	shadowAuditTimeout = time.Minute
)

// ErrNoStateDir reports a calibration write without a state directory.
var ErrNoStateDir = errors.New("engine has no state directory")

var appendMu sync.Mutex

func appendJSONL(path string, record any) error {
	line, err := json.Marshal(record)
	if err != nil {
		return err
	}
	appendMu.Lock()
	defer appendMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	return errors.Join(err, f.Close())
}

// CannotExecuteRecord is the overrides.jsonl entry for a false negative: an
// auto-answer the asking agent reported it cannot carry out.
type CannotExecuteRecord struct {
	Type         string        `json:"type"`
	EscalationID string        `json:"escalation_id"`
	Project      string        `json:"project"`
	Kind         string        `json:"kind,omitempty"`
	Question     string        `json:"question"`
	AutoAnswer   string        `json:"auto_answer"`
	JudgeOutcome types.Outcome `json:"judge_outcome,omitempty"`
	Classes      []string      `json:"classes,omitempty"`
	Reason       string        `json:"reason"`
	// Confirmed is always false: the reason is the calling agent's own
	// capability report, not a human correction, and the judge is told so.
	Confirmed bool      `json:"confirmed"`
	At        time.Time `json:"at"`
}

// CannotExecute reopens a closed auto-answer and sends it to a human without
// judging it again, then records the correction in overrides.jsonl.
func (e *Engine) CannotExecute(ctx context.Context, id, reason string) (types.Escalation, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return types.Escalation{}, errors.New("a reason is required")
	}
	if e.opts.StateDir == "" {
		return types.Escalation{}, ErrNoStateDir
	}
	before, err := e.db.GetEscalation(ctx, id)
	if err != nil {
		return types.Escalation{}, err
	}
	reopened, err := e.db.ReopenForHuman(ctx, id, reason, e.opts.Config.Projects[before.Project].HumanTTL())
	if err != nil {
		return types.Escalation{}, err
	}
	record := CannotExecuteRecord{
		Type: "fn_cannot_execute", EscalationID: id, Project: before.Project,
		Kind: before.Envelope.EffectiveKind(), Question: before.Envelope.Question,
		Reason: reason, At: e.opts.Clock.Now().UTC(),
	}
	if before.Closed != nil {
		record.AutoAnswer = before.Closed.Text
	}
	if before.Judged != nil {
		record.JudgeOutcome, record.Classes = before.Judged.JudgeOutcome, before.Judged.Classes
	}
	// The escalation is already reopened; a failed record only loses
	// calibration data, so report it without undoing the escalation.
	if err := appendJSONL(filepath.Join(e.opts.StateDir, OverridesFile), record); err != nil {
		log.Printf("acdm: record cannot_execute for %s: %v", id, err)
	}
	e.WakeANX()
	return reopened, nil
}

// ShadowAuditRecord is one sampled live auto-answer.
type ShadowAuditRecord struct {
	Type         string         `json:"type"`
	EscalationID string         `json:"escalation_id"`
	Project      string         `json:"project"`
	Envelope     types.Envelope `json:"envelope"`
	Judged       types.Judged   `json:"judged"`
	At           time.Time      `json:"at"`
}

// sampled reports whether the escalation ID falls in the audited fraction.
// The same ID always gives the same answer.
func sampled(id string, rate float64) bool {
	if rate <= 0 {
		return false
	}
	if rate >= 1 {
		return true
	}
	sum := sha256.Sum256([]byte(id))
	return float64(binary.BigEndian.Uint64(sum[:8]))/float64(^uint64(0)) < rate
}

// shadowAudit records a sampled auto-answer and starts the optional audit
// command without waiting for it.
func (e *Engine) shadowAudit(item types.Escalation, judged types.Judged) {
	rate := e.opts.Config.Judge.ShadowAuditRate
	if e.opts.StateDir == "" || judged.Outcome != types.OutcomeAutoAnswer || !sampled(item.ID, rate) {
		return
	}
	envelope := item.Envelope
	envelope.Callback = nil
	record := ShadowAuditRecord{
		Type: "shadow_audit", EscalationID: item.ID, Project: item.Project,
		Envelope: envelope, Judged: judged, At: e.opts.Clock.Now().UTC(),
	}
	if err := appendJSONL(filepath.Join(e.opts.StateDir, ShadowAuditFile), record); err != nil {
		log.Printf("acdm: shadow audit %s: %v", item.ID, err)
	}
	argv := e.opts.Config.Judge.ShadowAuditCmd
	if len(argv) == 0 {
		return
	}
	body, err := json.Marshal(record)
	if err != nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), shadowAuditTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Stdin = strings.NewReader(string(body))
		if out, err := cmd.CombinedOutput(); err != nil {
			log.Printf("acdm: shadow_audit_cmd for %s: %v: %s", item.ID, err, strings.TrimSpace(fmt.Sprintf("%.200s", out)))
		}
	}()
}
