package judge

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const defaultVerifyTimeout = time.Minute

type verdict struct {
	Escalate *bool  `json:"escalate"`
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
	var result *verdict
	if err == nil {
		err = json.Unmarshal([]byte(strings.TrimSpace(out)), &result)
		if err == nil && (result == nil || result.Escalate == nil) {
			err = errors.New("verifier output missing boolean escalate field")
		}
	}
	if err != nil {
		j.JudgeError = strings.TrimPrefix(j.JudgeError+"; verify_auto_answer: "+err.Error(), "; ")
	}
	switch {
	case err != nil && v.FailClosed:
		j.Outcome = types.OutcomeEscalate
		j.Guard = "verify_auto_answer failed closed"
	case err != nil:
		log.Printf("acdm: verify_auto_answer failed open: %v", err)
	case *result.Escalate:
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
