package driver

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func askArgs(t *testing.T, e types.Envelope, options map[string]any) []string {
	t.Helper()
	var args []string
	d := NewANXDriver(func(_ context.Context, argv []string, _ io.Reader) ([]byte, error) {
		args = argv
		return []byte(`{"ok":true,"result":{"ask_id":"event:ev_119"}}`), nil
	}, time.Second)
	if _, err := d.Deliver(t.Context(), types.DeliverRequest{DeliveryID: "d1", Envelope: e, Options: options}); err != nil {
		t.Fatal(err)
	}
	return args
}

func TestANXStructuredBrief(t *testing.T) {
	e := types.Envelope{
		Question: `ASK Avery — [@Sam](mention://agent/abc) merge the patch?
**Context:** Sign-in times out.
Stakes: New users can't connect.
I recommend deploying the patch.
Rationale: It restores retries.
Alternatives:
- Revert the previous release
- Keep investigating
If no answer: Stay on the current release.
PR: https://github.com/owner/repo/pull/119
Issue: https://tracker.example.org/SCA-1
CALLBACK: https://private.invalid/token`,
		SubjectRef: "card:sign-in", ExternalRef: "github:pr:owner/repo#119",
	}
	args := askArgs(t, e, map[string]any{"subject_ref": "card:catch-all"})
	for flag, want := range map[string]string{
		"--situation": "Sign-in times out.", "--impact": "New users can't connect.",
		"--recommend": "deploying the patch.", "--why": "It restores retries.",
		"--if-no-answer": "Stay on the current release.", "--subject-ref": "card:sign-in",
		"--": "@Sam merge the patch?",
	} {
		if i := slices.Index(args, flag); i < 0 || args[i+1] != want {
			t.Errorf("%s wanted %q in %q", flag, want, args)
		}
	}
	for _, want := range []string{"Revert the previous release", "Keep investigating", "Review=https://github.com/owner/repo/pull/119", "Review=https://tracker.example.org/SCA-1"} {
		if !slices.Contains(args, want) {
			t.Errorf("missing %q in %q", want, args)
		}
	}
	text := strings.Join(args, " ")
	if !strings.Contains(text, `{"subject_key":"github:pr:owner/repo#119"}`) || strings.Contains(text, "mention://") || strings.Contains(text, "private.invalid") || slices.Contains(args, "--subject-key") {
		t.Fatal(text)
	}
}

func TestANXDirectiveNamesAnyHuman(t *testing.T) {
	for _, question := range []string{"ASK Avery — merge the patch?", "ask Robin: merge the patch?", "ASK Jo / HUMAN_GATE (default: hold): merge the patch?", "HUMAN_GATE: merge the patch?"} {
		args := askArgs(t, types.Envelope{Question: question}, nil)
		if args[len(args)-1] != "merge the patch?" {
			t.Errorf("%q titled %q", question, args[len(args)-1])
		}
	}
	args := askArgs(t, types.Envelope{Question: "ASK whether to merge the patch?"}, nil)
	if args[len(args)-1] != "ASK whether to merge the patch?" {
		t.Errorf("lowercase word stripped: %q", args[len(args)-1])
	}
}

func TestANXBinaryBrief(t *testing.T) {
	e := types.Envelope{Question: "Merge owner/repo#119?", Kind: "human_gate",
		SubjectKey: "github:pr:owner/repo#119",
		Evidence:   map[string]any{"ci_summary": "All checks passed.", "review_summary": "Two approvals.", "blast_radius": "Only the importer changes."},
	}
	args := askArgs(t, e, nil)
	for _, want := range []string{"Approve: Merge owner/repo#119", "Hold / don't proceed", "Only the importer changes.", "Two approvals.", "PR=https://github.com/owner/repo/pull/119"} {
		if !slices.Contains(args, want) {
			t.Errorf("missing %q in %q", want, args)
		}
	}
	if slices.Contains(args, "--subject-ref") || slices.Contains(args, "--if-no-answer") || !strings.Contains(strings.Join(args, " "), "All checks passed.") {
		t.Fatal(args)
	}
	e.Question = "Merge " + strings.Repeat("字", 149) + " longword"
	args = askArgs(t, e, nil)
	if got := args[len(args)-1]; got != "Merge "+strings.Repeat("字", 149)+"…" {
		t.Fatalf("title cut inside a word: %q", got)
	}
}

func TestANXOverrideBrief(t *testing.T) {
	j := types.Judged{JudgeOutcome: types.OutcomeAutoAnswer, Outcome: types.OutcomeEscalate, Guard: "verify_auto_answer", Classes: []string{"example"}, Reasoning: "Covered by precedent", Urgency: types.UrgencyAsync}
	b := briefFor(types.Envelope{Question: "Proceed?"}, j)
	if !strings.Contains(b.why, "verify_auto_answer (class example)") || !strings.Contains(b.why, j.Reasoning) || strings.Contains(b.impact, "On hold") {
		t.Fatal(b)
	}
}
