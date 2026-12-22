package types_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func TestEnvelopeValidate(t *testing.T) {
	valid := types.Envelope{IdempotencyKey: "request-1", Project: "project-alpha", Question: "Proceed?"}
	for _, tc := range []struct {
		name    string
		edit    func(*types.Envelope)
		wantErr bool
		isLarge bool
	}{
		{name: "valid", edit: func(*types.Envelope) {}},
		{name: "missing key", edit: func(e *types.Envelope) { e.IdempotencyKey = "" }, wantErr: true},
		{name: "maximum key characters", edit: func(e *types.Envelope) {
			e.IdempotencyKey = strings.Repeat("é", types.MaxIdempotencyKeyChars)
		}},
		{name: "too many key characters", edit: func(e *types.Envelope) {
			e.IdempotencyKey = strings.Repeat("é", types.MaxIdempotencyKeyChars+1)
		}, wantErr: true},
		{name: "missing project", edit: func(e *types.Envelope) { e.Project = " " }, wantErr: true},
		{name: "missing question", edit: func(e *types.Envelope) { e.Question = " " }, wantErr: true},
		{name: "maximum question bytes", edit: func(e *types.Envelope) {
			e.Question = strings.Repeat("é", types.MaxQuestionBytes/2)
		}},
		{name: "question 413", edit: func(e *types.Envelope) {
			e.Question = strings.Repeat("é", types.MaxQuestionBytes/2) + "a"
		}, wantErr: true, isLarge: true},
		{name: "body 413", edit: func(e *types.Envelope) {
			e.Evidence = map[string]any{"notes": strings.Repeat("a", types.MaxEnvelopeBytes)}
		}, wantErr: true, isLarge: true},
		{name: "unsupported callback", edit: func(e *types.Envelope) {
			e.Callback = &types.CallbackSpec{Type: "other"}
		}, wantErr: true},
		{name: "exec callback", edit: func(e *types.Envelope) {
			e.Callback = &types.CallbackSpec{Type: types.CallbackExec, Preset: "project-receiver"}
		}},
		{name: "deadline must be UTC", edit: func(e *types.Envelope) {
			deadline := time.Date(2026, 1, 1, 0, 0, 0, 0, time.FixedZone("east", 3600))
			e.Deadline = &deadline
		}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := valid
			tc.edit(&e)
			err := e.Validate()
			if (err != nil) != tc.wantErr || errors.Is(err, types.ErrEnvelopeTooLarge) != tc.isLarge {
				t.Fatalf("Validate() = %v, want error %t, HTTP 413 classification %t", err, tc.wantErr, tc.isLarge)
			}
		})
	}
}

func TestDecodeEnvelopeBodyLimit(t *testing.T) {
	body := `{"idempotency_key":"request-1","project":"project-alpha","question":"Proceed?"}`
	atLimit := body + strings.Repeat(" ", types.MaxEnvelopeBytes-len(body))
	if _, err := types.DecodeEnvelope(strings.NewReader(atLimit)); err != nil {
		t.Fatalf("exactly 32 KiB: %v", err)
	}
	if _, err := types.DecodeEnvelope(strings.NewReader(atLimit + " ")); !errors.Is(err, types.ErrEnvelopeTooLarge) {
		t.Fatalf("oversized raw body: %v", err)
	}
	for _, input := range []string{body + " {}", body + "?", `null`, `{"unknown":true}`} {
		if _, err := types.DecodeEnvelope(strings.NewReader(input)); err == nil {
			t.Errorf("accepted invalid input %q", input)
		}
	}
}

func TestCanonicalEnvelopeIdempotency(t *testing.T) {
	first := readEnvelope(t, `{"project":"project-alpha","idempotency_key":"request-1","question":"Proceed?","evidence":{"cost":9007199254740992,"scope":{"b":2,"a":1}}}`)
	resubmitted := readEnvelope(t, `{
		"evidence":{"scope":{"a":1,"b":2},"cost":9007199254740992},
		"idempotency_key":"request-1","question":"Proceed?","project":"project-alpha"
	}`)
	changed := readEnvelope(t, `{"project":"project-alpha","idempotency_key":"request-1","question":"Proceed?","evidence":{"cost":9007199254740993,"scope":{"b":2,"a":1}}}`)

	hash := envelopeHash(t, first)
	if got := envelopeHash(t, resubmitted); got != hash {
		t.Errorf("canonical resubmission hashes differ, want HTTP 200: %s != %s", got, hash)
	}
	if got := envelopeHash(t, changed); got == hash {
		t.Errorf("different body shares original hash, want HTTP 409")
	}

	data, err := json.Marshal(changed)
	if err != nil {
		t.Fatal(err)
	}
	var stored types.Envelope
	if err := json.Unmarshal(data, &stored); err != nil {
		t.Fatal(err)
	}
	if envelopeHash(t, stored) != envelopeHash(t, changed) {
		t.Error("JSON storage round trip changed evidence precision")
	}

	resubmitted.Evidence["scope"] = json.RawMessage(`{"b": 2, "a": 1}`)
	if envelopeHash(t, resubmitted) != hash {
		t.Error("raw JSON with reordered nested keys changed the canonical hash")
	}
	if first.EffectiveKind() != types.DefaultKind {
		t.Errorf("EffectiveKind() = %q", first.EffectiveKind())
	}
}

func readEnvelope(t *testing.T, body string) types.Envelope {
	t.Helper()
	e, err := types.DecodeEnvelope(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func envelopeHash(t *testing.T, e types.Envelope) string {
	t.Helper()
	hash, err := e.CanonicalHash()
	if err != nil {
		t.Fatal(err)
	}
	if len(hash) != 64 {
		t.Fatalf("invalid SHA-256 length: %d", len(hash))
	}
	return hash
}

func TestFactFingerprint(t *testing.T) {
	base := func() types.Envelope {
		return types.Envelope{IdempotencyKey: "a", Project: "p", Question: "Proceed now?",
			Evidence: map[string]any{"cost": "$5", "multica_comment": "1"}}
	}
	want, err := base().FactFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		change func(*types.Envelope)
		same   bool
	}{
		"key":            {func(e *types.Envelope) { e.IdempotencyKey = "b" }, true},
		"supersedes":     {func(e *types.Envelope) { e.Supersedes = "a" }, true},
		"deadline":       {func(e *types.Envelope) { e.Deadline = &deadline }, true},
		"comment":        {func(e *types.Envelope) { e.Evidence["multica_comment"] = "2" }, true},
		"whitespace":     {func(e *types.Envelope) { e.Question = " Proceed\nnow? " }, true},
		"explicit kind":  {func(e *types.Envelope) { e.Kind = types.DefaultKind }, true},
		"evidence":       {func(e *types.Envelope) { e.Evidence["cost"] = "$6" }, false},
		"recommendation": {func(e *types.Envelope) { e.Recommendation = "yes" }, false},
		"default":        {func(e *types.Envelope) { e.Default = "hold" }, false},
		"kind":           {func(e *types.Envelope) { e.Kind = "human_gate" }, false},
		"p0":             {func(e *types.Envelope) { e.P0 = true }, false},
		"callback":       {func(e *types.Envelope) { e.Callback = &types.CallbackSpec{Type: types.CallbackWait} }, false},
	} {
		env := base()
		tc.change(&env)
		got, err := env.FactFingerprint()
		if err != nil || (got == want) != tc.same {
			t.Errorf("%s: same = %v, want %v (%v)", name, got == want, tc.same, err)
		}
	}
	env := base()
	if _, err := env.FactFingerprint(); err != nil || env.Evidence["multica_comment"] != "1" {
		t.Errorf("fingerprint changed the envelope: %+v, %v", env, err)
	}
}
