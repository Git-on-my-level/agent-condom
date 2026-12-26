package driver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func TestANXReconcileMissingAnswerAndAmbiguousWrite(t *testing.T) {
	for _, tc := range []struct {
		status, marker, answerID string
		wantAnswer, wantClosure  bool
	}{
		{"answered", "d1", "ev_1", true, false},
		{"answered", "d1", "ev_2", false, false},
		{"answered", "d2", "ev_1", false, false},
		{"withdrawn", "d1", "", false, true},
	} {
		d := NewANXDriver(func(_ context.Context, args []string, _ io.Reader) ([]byte, error) {
			if args[0] == "gh" {
				return []byte(`{"state":"MERGED","url":"https://github.com/org/repo/pull/1"}`), nil
			}
			if args[2] != "thread" || args[3] != "event:ev_1" {
				t.Fatalf("unexpected write %q", args)
			}
			return fmt.Appendf(nil, `{"ok":true,"result":{"thread":{"mailbox":"done"},"entries":[
				{"kind":"proposal","id":"ev_1","status":%q,"details":"acdm delivery_id: %s"},
				{"kind":"decision","actor":{"kind":"human","display":"David"},"proposal_event_id":%q,"outcome":"answered","chosen_text":"Hold"}
			]}}`, tc.status, tc.marker, tc.answerID), nil
		}, time.Second)
		var env types.Envelope
		if tc.wantClosure {
			env.SubjectKey = "github:pr:org/repo#1"
		}
		result, err := d.Reconcile(t.Context(), types.Delivery{Handle: "event:ev_1", DeliveryID: "d1"}, env, false)
		if err != nil || (result.Choice == "Hold") != tc.wantAnswer || (result.ExternalClosure != "") != tc.wantClosure {
			t.Errorf("%+v: %+v %v", tc, result, err)
		}
	}
}

func TestANXOnlyUnambiguousMergeLinks(t *testing.T) {
	const url = "https://github.com/org/repo/pull/1"
	env := types.Envelope{Question: "Merge org/repo#1?\nPR: " + url}
	if got := linkedPR(env); got != url {
		t.Fatal(got)
	}
	env.Question += "\nPR: https://github.com/org/repo/pull/2"
	if got := linkedPR(env); got != "" {
		t.Fatal(got)
	}
	env.Question = "Approve a rollout after merge?\nContext: " + url
	if got := linkedPR(env); got != "" {
		t.Fatal(got)
	}
}

func TestANXIssueRef(t *testing.T) {
	for url, want := range map[string]string{
		"https://multica.example/team/issues/SCA-123?view=all": "SCA-123",
		"https://github.com/owner/repo/issues/123":             "",
		"https://multica.example/issue/--help":                 "",
	} {
		if got := multicaID(types.Envelope{Evidence: map[string]any{"multica_issue_url": url}}); got != want {
			t.Errorf("issue for %q = %q, want %q", url, got, want)
		}
	}
	for _, env := range []types.Envelope{
		{Subject: &types.Subject{Key: "SCA-123", URL: "https://tracker.example/issues/SCA-123"}},
		{Evidence: map[string]any{"issue_id": "SCA-123", "issue_identifier": "SCA-123"}},
	} {
		if got := multicaID(env); got != "" {
			t.Errorf("generic reference inferred Multica issue %q", got)
		}
	}
	for _, env := range []types.Envelope{
		{Subject: &types.Subject{Key: "multica:SCA-123"}},
		{Evidence: map[string]any{"multica_issue": "SCA-123"}},
		{Evidence: map[string]any{"multica_issue_id": "SCA-123"}},
	} {
		if got := multicaID(env); got != "SCA-123" {
			t.Errorf("Multica reference = %q", got)
		}
	}
}

func TestANXWriteConflictOnly(t *testing.T) {
	d := NewANXDriver(func(_ context.Context, args []string, _ io.Reader) ([]byte, error) {
		switch {
		case args[0] == "gh":
			return []byte(`{"state":"MERGED","url":"https://github.com/org/repo/pull/1"}`), nil
		case args[2] == "thread":
			return []byte(`{"ok":true,"result":{"thread":{"ref":"t","open_inbox_item_id":"i"},"entries":[{"kind":"proposal","id":"ev_1","status":"open","inbox_item_id":"i","details":"acdm delivery_id: d1"}]}}`), nil
		default:
			return []byte(`{"ok":false,"error":{"code":"conflict","message":"another path won","retryable":true}}`), nil
		}
	}, time.Second)
	ctx := t.Context()
	if err := d.Withdraw(ctx, types.WithdrawRequest{Handle: "h"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.OpenCount(ctx, types.OpenCountRequest{}); err == nil {
		t.Fatal("read conflict swallowed")
	}
	result, err := d.Reconcile(ctx, types.Delivery{Handle: "event:ev_1", DeliveryID: "d1"}, types.Envelope{SubjectKey: "github:pr:org/repo#1"}, false)
	if err != nil || result.ExternalClosure != "ANX reply conflict, settled elsewhere" {
		t.Fatal(result, err)
	}
}

func TestNotifyMulticaRejectsMissingIssueOrClosedState(t *testing.T) {
	ctx := t.Context()
	if err := NotifyMultica(ctx, types.CallbackPayload{}); err == nil {
		t.Fatal("expected error for missing Multica issue")
	}
	payload := types.CallbackPayload{
		Escalation: types.Escalation{
			Envelope: types.Envelope{ExternalRef: "multica:SCA-123"},
		},
	}
	if err := NotifyMultica(ctx, payload); err == nil {
		t.Fatal("expected error for nil Closed info")
	}
}

func TestNotifyMulticaReturnsPermanentOnInvalidInput(t *testing.T) {
	ctx := t.Context()
	if err := NotifyMultica(ctx, types.CallbackPayload{}); !errors.Is(err, types.ErrPermanent) {
		t.Fatalf("missing issue err = %v, want ErrPermanent", err)
	}
	payload := types.CallbackPayload{
		Escalation: types.Escalation{
			Envelope: types.Envelope{ExternalRef: "multica:SCA-123"},
		},
	}
	if err := NotifyMultica(ctx, payload); !errors.Is(err, types.ErrPermanent) {
		t.Fatalf("nil Closed err = %v, want ErrPermanent", err)
	}
}
