package driver

import (
	"errors"
	"testing"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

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
