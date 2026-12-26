package judge

import (
	"strings"
	"testing"
	"unicode/utf8"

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

func TestVerifyAutoAnswerRejectsNullAndMissingEscalateField(t *testing.T) {
	for _, tc := range []struct {
		name   string
		output string
	}{
		{"null", `null`},
		{"empty object", `{}`},
		{"null escalate", `{"escalate":null}`},
		{"error object without escalate", `{"error":"rate limited"}`},
	} {
		t.Run(tc.name+"/fail_closed", func(t *testing.T) {
			v := &config.VerifyConfig{
				Argv:       []string{"/bin/sh", "-c", "cat >/dev/null; printf '%s' '" + tc.output + "'"},
				FailClosed: true,
			}
			j := types.Judged{Outcome: types.OutcomeAutoAnswer}
			verifyAutoAnswer(t.Context(), v, types.Envelope{Project: "default", Question: "Proceed?"}, &j)
			if j.Outcome != types.OutcomeEscalate || j.Guard != "verify_auto_answer failed closed" {
				t.Fatalf("expected fail-closed escalation for %s, got %+v", tc.output, j)
			}
			if !strings.Contains(j.JudgeError, "missing boolean escalate field") {
				t.Fatalf("JudgeError = %q", j.JudgeError)
			}
		})
		t.Run(tc.name+"/fail_open", func(t *testing.T) {
			v := &config.VerifyConfig{
				Argv:       []string{"/bin/sh", "-c", "cat >/dev/null; printf '%s' '" + tc.output + "'"},
				FailClosed: false,
			}
			j := types.Judged{Outcome: types.OutcomeAutoAnswer}
			verifyAutoAnswer(t.Context(), v, types.Envelope{Project: "default", Question: "Proceed?"}, &j)
			if j.Outcome != types.OutcomeAutoAnswer || !strings.Contains(j.JudgeError, "missing boolean escalate field") {
				t.Fatalf("expected fail-open with judge_error for %s, got %+v", tc.output, j)
			}
		})
	}
}

func TestVerifyAutoAnswerReasonDefaultAndRuneTruncation(t *testing.T) {
	v := &config.VerifyConfig{
		Argv: []string{"/bin/sh", "-c", `cat >/dev/null; printf '%s' '{"escalate":true,"reason":"   "}'`},
	}
	j := types.Judged{Outcome: types.OutcomeAutoAnswer}
	verifyAutoAnswer(t.Context(), v, types.Envelope{Project: "default", Question: "Proceed?"}, &j)
	if j.Outcome != types.OutcomeEscalate || j.Guard != "verify_auto_answer: no reason given" {
		t.Fatalf("empty reason = %+v", j)
	}

	longReason := strings.Repeat("é", 350)
	vLong := &config.VerifyConfig{
		Argv: []string{"/bin/sh", "-c", `cat >/dev/null; printf '{"escalate":true,"reason":"%s"}' "$REASON"`},
		Env:  map[string]string{"REASON": longReason},
	}
	jLong := types.Judged{Outcome: types.OutcomeAutoAnswer}
	verifyAutoAnswer(t.Context(), vLong, types.Envelope{Project: "default", Question: "Proceed?"}, &jLong)
	if jLong.Outcome != types.OutcomeEscalate {
		t.Fatalf("long reason did not escalate: %+v", jLong)
	}
	gotReason := strings.TrimPrefix(jLong.Guard, "verify_auto_answer: ")
	if !utf8.ValidString(gotReason) || utf8.RuneCountInString(gotReason) != 301 || !strings.HasSuffix(gotReason, "…") {
		t.Fatalf("truncated reason runes=%d valid=%v suffix=%q", utf8.RuneCountInString(gotReason), utf8.ValidString(gotReason), gotReason[len(gotReason)-3:])
	}
}
