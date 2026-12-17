package judge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const (
	maxOverrides           = 20
	defaultVerifyTimeout   = time.Minute
	defaultOverrideTimeout = 5 * time.Second
)

// Override is one human-labelled correction shown to the judge, such as a
// cannot_execute record. Records are opaque JSON objects; a record with a
// "project" field is shown only for that project.
type Override map[string]any

// overrides returns the most recent records from OverridesFile and
// OverridesCmd for the project. A missing file is not an error.
func (r ChainRunner) overrides(ctx context.Context, project string) ([]Override, error) {
	var all []Override
	var errs []error
	if r.OverridesFile != "" {
		records, err := readOverrides(r.OverridesFile)
		if err != nil {
			errs = append(errs, fmt.Errorf("overrides file: %w", err))
		}
		all = append(all, records...)
	}
	if len(r.OverridesCmd) > 0 {
		input, _ := json.Marshal(map[string]string{"project": project})
		out, err := execute(ctx, r.OverridesCmd, nil, string(input), defaultOverrideTimeout)
		if err == nil {
			var records []Override
			if err = json.Unmarshal([]byte(out), &records); err == nil {
				all = append(all, records...)
			}
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("overrides command: %w", err))
		}
	}
	kept := make([]Override, 0, len(all))
	for _, record := range all {
		if p, ok := record["project"].(string); !ok || p == "" || p == project {
			kept = append(kept, record)
		}
	}
	if len(kept) > maxOverrides {
		kept = kept[len(kept)-maxOverrides:]
	}
	return kept, errors.Join(errs...)
}

func readOverrides(path string) ([]Override, error) {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, rest)
		}
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var records []Override
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 64*1024), types.MaxEnvelopeBytes)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		var record Override
		if line == "" || json.Unmarshal([]byte(line), &record) != nil {
			continue
		}
		records = append(records, record)
	}
	return records, scanner.Err()
}

type verdict struct {
	Escalate bool   `json:"escalate"`
	Reason   string `json:"reason"`
}

// verifyAutoAnswer asks the configured second opinion about an auto-answer.
// It can only upgrade the outcome to escalate.
func verifyAutoAnswer(ctx context.Context, v *config.VerifyConfig, e types.Envelope, j *types.Judged) {
	if v == nil || j.Outcome != types.OutcomeAutoAnswer {
		return
	}
	timeout := defaultVerifyTimeout
	if v.Timeout != "" {
		if d, err := time.ParseDuration(v.Timeout); err == nil && d > 0 {
			timeout = d
		}
	}
	input, err := json.Marshal(struct {
		Envelope types.Envelope `json:"envelope"`
		Judged   types.Judged   `json:"judged"`
	}{judgeEnvelope(e), *j})
	var out string
	if err == nil {
		out, err = execute(ctx, v.Argv, v.Env, string(input), timeout)
	}
	var result verdict
	if err == nil {
		err = json.Unmarshal([]byte(strings.TrimSpace(out)), &result)
	}
	switch {
	case err != nil && v.FailClosed:
		j.Outcome = types.OutcomeEscalate
		j.Guard = "verify_auto_answer failed closed"
		j.JudgeError = strings.TrimSpace(j.JudgeError + "; verify_auto_answer: " + err.Error())
	case err != nil:
		log.Printf("acdm: verify_auto_answer failed open: %v", err)
		j.JudgeError = strings.TrimPrefix(j.JudgeError+"; verify_auto_answer: "+err.Error(), "; ")
	case result.Escalate:
		j.Outcome = types.OutcomeEscalate
		reason := strings.TrimSpace(result.Reason)
		if reason == "" {
			reason = "no reason given"
		}
		j.Guard = "verify_auto_answer: " + shortReason(reason)
	}
}

func shortReason(reason string) string {
	if runes := []rune(reason); len(runes) > 300 {
		return string(runes[:300]) + "…"
	}
	return reason
}
