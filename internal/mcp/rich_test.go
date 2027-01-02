package mcp

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

type captureClient struct {
	Client
	envelope types.Envelope
}

func (c *captureClient) Submit(_ context.Context, e types.Envelope) (types.Escalation, bool, error) {
	c.envelope = e
	return types.Escalation{ID: "n-1", State: types.StateClosed, Closed: &types.ClosedInfo{State: types.ClosedResolved}}, true, nil
}

func TestAskForwardsRichFields(t *testing.T) {
	args := json.RawMessage(`{"idempotency_key":"k","project":"default","question":"Ship?",
		"attachments":[{"path":"shot.png"}],"dashboard_links":[{"slug":"s"}],"visuals":[{"k":1}],"items":[{"id":"a","label":"A"},{"id":"b","label":"B"}]}`)
	client := &captureClient{}
	if got := call(t.Context(), client, "acdm_ask", args); got.IsError {
		t.Fatal(got.Content)
	}
	e := client.envelope
	if !filepath.IsAbs(e.Attachments[0].Path) || e.DashboardLinks[0].Slug != "s" || len(e.Visuals) != 1 || len(e.Items) != 2 {
		t.Fatalf("%+v", e)
	}
	// Over HTTP the path would belong to another machine.
	if got := call(t.Context(), remoteWorker{client}, "acdm_ask", args); !got.IsError || !strings.Contains(got.Content[0].Text, "local files") {
		t.Fatal(got)
	}
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(toolList[0].InputSchema, &schema); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"attachments", "dashboard_links", "visuals", "items"} {
		if schema.Properties[field] == nil {
			t.Errorf("acdm_ask does not advertise %s", field)
		}
	}
}
