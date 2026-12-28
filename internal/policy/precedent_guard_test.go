package policy_test

import (
	"errors"
	"testing"

	"github.com/Git-on-my-level/agent-condom/internal/policy"
)

func TestValidatePrecedentWrite(t *testing.T) {
	// Standing policy rules pass, even when mentioning PRs/deletions/deploys in general.
	for _, tc := range []struct{ rule, q string }{
		{"Postgres only. No second datastore until we outgrow it.", "Which database do we build on?"},
		{"Admin-merge PRs once all required CI checks are green.", "When may agents use --admin merge?"},
		{"Never delete user audio; move to Coldline after 30 days.", "Storage lifecycle policy?"},
		{"Allow link https://example.com/123456789 and uuid 123e4567-e89b-12d3-a456-426614174000", "Link policy?"},
	} {
		if err := policy.ValidatePrecedentWrite(tc.rule, tc.q, tc.rule, false); err != nil {
			t.Errorf("standing rule rejected: %q: %v", tc.rule, err)
		}
	}

	// One-time tactical approvals are refused unless allowOneTime is true.
	for _, tc := range []struct{ rule, q string }{
		{"Yes, merge this PR", "Merge PR #42?"},
		{"Land PR #123 now", "Ready to land?"},
		{"Delete this branch now", ""},
		{"Approved", "Merge PR #99 now?"},
		{"LGTM", "Deploy the worker now?"},
		{"Go ahead", "Run this database migration now?"},
	} {
		err := policy.ValidatePrecedentWrite(tc.rule, tc.q, tc.rule, false)
		if !errors.Is(err, policy.ErrPrecedentOneTime) {
			t.Errorf("expected ErrPrecedentOneTime for (%q, %q), got %v", tc.rule, tc.q, err)
		}
		if err := policy.ValidatePrecedentWrite(tc.rule, tc.q, tc.rule, true); err != nil {
			t.Errorf("allowOneTime should permit (%q, %q), got %v", tc.rule, tc.q, err)
		}
	}

	// Secrets are always refused, even with allowOneTime=true, including in URLs and extra fields.
	for _, secret := range []string{
		"Use key " + "AKIA" + "IOSFODNN7EXAMPLE for staging",
		"Token is " + "sk-" + "1234567890abcdefghijklmnop",
		"ghp" + "_1234567890abcdefghijklmnopqrstuvwxyz",
		"anxd" + "_1234567890abcdef123456",
		"sc" + "_1234567890abcdef123456",
		"password" + "=supersecretvalue",
		"-----BEGIN " + "RSA PRIVATE KEY-----",
		"SSN 123-45-6789",
		"https://alice:hunter2@db.internal/prod",
		"https://api.example.com/v1?api_key=" + "sk-" + "1234567890abcdefghijklmnop",
	} {
		if err := policy.ValidatePrecedentWrite(secret, "", "", true); !errors.Is(err, policy.ErrPrecedentSecret) {
			t.Errorf("expected ErrPrecedentSecret for %q, got %v", secret, err)
		}
	}
	// Secrets in extra fields (e.g. Condition) are also refused.
	if err := policy.ValidatePrecedentWrite("Allow staging sync", "", "", true, "when password"+"=supersecretvalue"); !errors.Is(err, policy.ErrPrecedentSecret) {
		t.Errorf("expected ErrPrecedentSecret for secret in extra field, got %v", err)
	}
}
