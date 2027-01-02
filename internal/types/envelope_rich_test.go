package types_test

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func TestRichEnvelopeFields(t *testing.T) {
	const prefix = `{"idempotency_key":"k","project":"default","question":"Proceed?",`
	for _, tc := range []struct {
		name, fields string
		ok, large    bool
	}{
		{name: "all", ok: true, fields: `"attachments":[{"id":"a"},{"path":"/x.png","caption":"c","role":"after"}],"dashboard_links":[{"slug":"s"}],"visuals":[ {"k":1} ],"items":[{"id":"1","label":"One"}]`},
		{name: "empty attachment", fields: `"attachments":[{"caption":"c"}]`},
		{name: "too many attachments", fields: `"attachments":[` + strings.Repeat(`{"id":"a"},`, types.MaxAttachments) + `{"id":"a"}]`},
		{name: "unknown attachment key", fields: `"attachments":[{"id":"a","url":"x"}]`},
		{name: "no slug", fields: `"dashboard_links":[{"label":"l"}]`},
		{name: "visual is not an object", fields: `"visuals":[[1]]`},
		{name: "null visual", fields: `"visuals":[null]`},
		{name: "item without label", fields: `"items":[{"id":"1"}]`},
		{name: "duplicate item", fields: `"items":[{"id":"1","label":"a"},{"id":"1","label":"b"}]`},
		{name: "large visual", ok: true, fields: `"visuals":[{"k":"` + strings.Repeat("a", types.MaxVisualsBytes-8) + `"}]`},
		{name: "oversized visual", large: true, fields: `"visuals":[{"k":"` + strings.Repeat("a", types.MaxVisualsBytes) + `"}]`},
	} {
		e, err := types.DecodeEnvelope(strings.NewReader(prefix + tc.fields + "}"))
		if (err == nil) != tc.ok || errors.Is(err, types.ErrEnvelopeTooLarge) != tc.large {
			t.Errorf("%s: %v", tc.name, err)
		}
		if tc.ok {
			if err := e.Validate(); err != nil {
				t.Errorf("%s: Validate() = %v", tc.name, err)
			}
			data, _ := json.Marshal(e)
			var stored types.Envelope
			if err := json.Unmarshal(data, &stored); err != nil || envelopeHash(t, stored) != envelopeHash(t, e) {
				t.Errorf("%s: storage round trip changed the envelope (%v)", tc.name, err)
			}
		}
	}
}

func TestAttachmentPaths(t *testing.T) {
	e := types.Envelope{Attachments: []types.Attachment{{Path: "shot.png"}, {ID: "a"}}}
	if err := e.ResolveAttachmentPaths(); err != nil {
		t.Fatal(err)
	}
	if got := e.Attachments[0].Path; !filepath.IsAbs(got) || filepath.Base(got) != "shot.png" || e.Attachments[1].Path != "" {
		t.Fatalf("%+v", e.Attachments)
	}
	if e.RejectAttachmentPaths() == nil {
		t.Fatal("accepted a local path")
	}
	wsID := types.Envelope{Attachments: []types.Attachment{{ID: "   ", Path: "/etc/passwd"}}}
	if wsID.RejectAttachmentPaths() == nil {
		t.Fatal("accepted a whitespace-only attachment id with local path")
	}
	both := types.Envelope{Attachments: []types.Attachment{{ID: "att_1", Path: "/etc/passwd"}}}
	if both.RejectAttachmentPaths() == nil {
		t.Fatal("accepted a remote attachment carrying a local path alongside an id")
	}
	e.Attachments = e.Attachments[1:]
	if err := e.RejectAttachmentPaths(); err != nil {
		t.Fatal(err)
	}
}
