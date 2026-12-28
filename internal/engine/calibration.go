package engine

import (
	"bytes"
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
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const (
	// ShadowAuditFile collects sampled auto-answers for later review.
	ShadowAuditFile = "shadow-audit.jsonl"

	shadowAuditTimeout = time.Minute
	onPrecedentTimeout = 15 * time.Second
)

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
	envelope.PreferredHandle = ""
	record := ShadowAuditRecord{
		Type: "shadow_audit", EscalationID: item.ID, Project: item.Project,
		Envelope: envelope, Judged: judged, At: e.opts.Clock.Now().UTC(),
	}
	if err := appendJSONL(filepath.Join(e.opts.StateDir, ShadowAuditFile), record); err != nil {
		log.Printf("acdm: shadow audit %s: %v", item.ID, err)
	}
	argv := slices.Clone(e.opts.Config.Judge.ShadowAuditCmd)
	if len(argv) == 0 || argv[0] == "" {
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
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return killProcessGroup(cmd.Process) }
		cmd.WaitDelay = time.Second
		cmd.Stdin = bytes.NewReader(body)
		var out limitedBuffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Start()
		if err == nil {
			err = cmd.Wait()
			_ = killProcessGroup(cmd.Process)
		}
		if err != nil {
			log.Printf("acdm: shadow_audit_cmd for %s: %v: %s", item.ID, err, strings.TrimSpace(fmt.Sprintf("%.200s", out.String())))
		}
	}()
}

// NotifyPrecedent runs the project's optional on_precedent_cmd asynchronously
// with the created standing precedent JSON on stdin. Context-only automatic
// precedents are not forwarded to external ruling ledgers.
func (e *Engine) NotifyPrecedent(p types.Precedent) {
	if p.Status == "context" {
		return
	}
	project, ok := e.opts.Config.Projects[p.Project]
	if !ok {
		return
	}
	argv := slices.Clone(project.OnPrecedentCmd)
	if len(argv) == 0 || argv[0] == "" {
		return
	}
	body, err := json.Marshal(p)
	if err != nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), onPrecedentTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return killProcessGroup(cmd.Process) }
		cmd.WaitDelay = time.Second
		cmd.Stdin = bytes.NewReader(body)
		var out limitedBuffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Start()
		if err == nil {
			err = cmd.Wait()
			_ = killProcessGroup(cmd.Process)
		}
		if err != nil {
			log.Printf("acdm: on_precedent_cmd for %s: %v: %s", p.ID, err, strings.TrimSpace(fmt.Sprintf("%.200s", out.String())))
		}
	}()
}

const maxShadowAuditOutput = 4 << 10

type limitedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if remain := maxShadowAuditOutput - b.buf.Len(); remain > 0 {
		if len(p) > remain {
			_, _ = b.buf.Write(p[:remain])
		} else {
			_, _ = b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func killProcessGroup(proc *os.Process) error {
	if proc == nil || proc.Pid <= 0 {
		return nil
	}
	err := syscall.Kill(-proc.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}
