package judge

import (
	"strings"
	"testing"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func TestVerifyAutoAnswerFailClosedJudgeErrorHasNoLeadingSeparator(t *testing.T) {
	v := &config.VerifyConfig{
		Argv:       []string{"/bin/sh", "-c", "exit 3"},
		FailClosed: true,
	}
	j := types.Judged{Outcome: types.OutcomeAutoAnswer}
	verifyAutoAnswer(t.Context(), v, types.Envelope{Project: "default", Question: "Proceed?"}, &j)
	if j.Outcome != types.OutcomeEscalate || j.Guard != "verify_auto_answer failed closed" {
		t.Fatalf("judged = %+v", j)
	}
	if !strings.HasPrefix(j.JudgeError, "verify_auto_answer: ") {
		t.Fatalf("JudgeError = %q, want prefix %q", j.JudgeError, "verify_auto_answer: ")
	}
}
