package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/api"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const askArgs = `{"idempotency_key":"req-1","project":"default","question":"Proceed?"}`

type askingClient struct {
	Client
	polls     []time.Duration
	deadline  time.Time
	closeOn   int
	duplicate bool
}

func (c *askingClient) Submit(context.Context, types.Envelope) (types.Escalation, bool, error) {
	return types.Escalation{ID: "node-1", State: types.StateDelivered}, !c.duplicate, nil
}

func (c *askingClient) Get(ctx context.Context, id string, wait time.Duration) (types.Escalation, error) {
	c.polls = append(c.polls, wait)
	c.deadline, _ = ctx.Deadline()
	if c.closeOn == 0 {
		<-ctx.Done()
		return types.Escalation{}, ctx.Err()
	}
	current := types.Escalation{ID: id, State: types.StateDelivered}
	if len(c.polls) == c.closeOn {
		current.State = types.StateClosed
		current.Closed = &types.ClosedInfo{State: types.ClosedResolved, Choice: "approve"}
	}
	return current, nil
}

func TestAskUsesBoundedPolls(t *testing.T) {
	client := &askingClient{closeOn: 2}
	start := time.Now()
	result := call(t.Context(), client, "acdm_ask", json.RawMessage(askArgs))
	if result.IsError || len(client.polls) != 2 {
		t.Fatalf("Ask = %+v, polls %v", result, client.polls)
	}
	for _, wait := range client.polls {
		if wait != api.MaxWait {
			t.Fatalf("poll wait = %s", wait)
		}
	}
	if budget := client.deadline.Sub(start); budget < 50*time.Second || budget > 51*time.Second {
		t.Fatalf("ask wait budget = %s", budget)
	}
}

func TestAskReturnsMinimalPendingResultAtTimeout(t *testing.T) {
	for _, duplicate := range []bool{false, true} {
		client := &askingClient{duplicate: duplicate}
		result, err := runTool(t.Context(), client, "acdm_ask", json.RawMessage(askArgs), 5*time.Millisecond)
		data, marshalErr := json.Marshal(result)
		want := `{"id":"node-1","status":"pending","action_performed":false,"human_response":false`
		if duplicate {
			want += `,"duplicate":true`
		}
		want += `}`
		if err != nil || marshalErr != nil || string(data) != want {
			t.Fatalf("pending result = %s, %v, %v", data, err, marshalErr)
		}
	}
}

func TestServeKeepsProtocolErrorsOnTheWire(t *testing.T) {
	input := `{
{"jsonrpc":"2.0","id":"unknown","method":"unknown"}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"unknown"}}
`
	var output bytes.Buffer
	if err := Serve(t.Context(), strings.NewReader(input), &output, nil, "test"); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(&output)
	for i, code := range []int{-32700, -32601, -32602} {
		var message response
		if err := decoder.Decode(&message); err != nil || message.Error == nil || message.Error.Code != code {
			t.Fatalf("response %d = %+v, %v", i, message, err)
		}
	}
	if decoder.More() {
		t.Fatal("received an unexpected response to a notification")
	}
}

func TestToolListAdvertisesAcdmNames(t *testing.T) {
	var output bytes.Buffer
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n"
	if err := Serve(t.Context(), strings.NewReader(input), &output, nil, "test"); err != nil {
		t.Fatal(err)
	}
	var message struct {
		Result struct {
			Tools []struct {
				Name        string          `json:"name"`
				Description string          `json:"description"`
				InputSchema json.RawMessage `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(output.Bytes(), &message); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range message.Result.Tools {
		names = append(names, tool.Name)
		if len(tool.Description) > 400 {
			t.Fatalf("%s description is %d bytes", tool.Name, len(tool.Description))
		}
		if tool.Name == "acdm_ask" {
			assertAskSchema(t, tool.InputSchema)
			for _, phrase := range []string{"unresolved decision", "Do not reconfirm existing in-scope human authorization", "delivery iterations", "hints are advisory", "independent fresh human requirement", "neither closed status nor an auto-answer implies human approval"} {
				if !strings.Contains(tool.Description, phrase) {
					t.Errorf("ask description missing %q", phrase)
				}
			}
		}
	}
	if got, want := strings.Join(names, ","), "acdm_ask,acdm_status,acdm_withdraw"; got != want {
		t.Fatalf("tools = %s, want %s", got, want)
	}
}

func TestLegacyGatekeeperNamesStillCall(t *testing.T) {
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"gatekeeper_status","arguments":{"id":"node-1"}}}` + "\n"
	client := &statusClient{}
	var output bytes.Buffer
	if err := Serve(t.Context(), strings.NewReader(input), &output, client, "test"); err != nil {
		t.Fatal(err)
	}
	var message struct {
		Error  *rpcError  `json:"error"`
		Result toolResult `json:"result"`
	}
	if err := json.Unmarshal(output.Bytes(), &message); err != nil {
		t.Fatal(err)
	}
	if message.Error != nil || message.Result.IsError || client.gotID != "node-1" {
		t.Fatalf("legacy call = %+v, id %q", message, client.gotID)
	}
}

type statusClient struct {
	Client
	gotID string
}

func (c *statusClient) Get(_ context.Context, id string, _ time.Duration) (types.Escalation, error) {
	c.gotID = id
	return types.Escalation{ID: id, State: types.StateDelivered}, nil
}

func assertAskSchema(t *testing.T, data []byte) {
	t.Helper()
	var schema struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Type        string `json:"type"`
			MaxLength   int    `json:"maxLength"`
			Description string `json:"description"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	property := schema.Properties["approval_requirement"]
	if property.Type != "string" || property.MaxLength != 8192 || !strings.Contains(property.Description, "Independent rule requiring a fresh human decision only") {
		t.Fatalf("approval_requirement schema = %+v", property)
	}
	for _, name := range schema.Required {
		if name == "approval_requirement" {
			t.Fatal("approval_requirement must remain optional")
		}
	}
}

type receiptClient struct {
	Client
	current   types.Escalation
	duplicate bool
	submitted types.Envelope
	gets      int
	withdraws int
}

func (c *receiptClient) Submit(_ context.Context, envelope types.Envelope) (types.Escalation, bool, error) {
	c.submitted = envelope
	return c.current, !c.duplicate, nil
}

func (c *receiptClient) Get(context.Context, string, time.Duration) (types.Escalation, error) {
	c.gets++
	return c.current, nil
}

func (c *receiptClient) Withdraw(context.Context, string) error {
	c.withdraws++
	return nil
}

func receiptCases() []struct {
	name   string
	closed *types.ClosedInfo
	human  bool
} {
	return []struct {
		name   string
		closed *types.ClosedInfo
		human  bool
	}{
		{"empty closure", nil, false},
		{"unattributed", &types.ClosedInfo{State: types.ClosedResolved, Choice: "approve"}, false},
		{"blank by", &types.ClosedInfo{State: types.ClosedResolved, By: " \t", Surface: "slack", DeliveryID: "d-1"}, false},
		{"blank surface", &types.ClosedInfo{State: types.ClosedResolved, By: "human", Surface: " \n", DeliveryID: "d-1"}, false},
		{"blank delivery", &types.ClosedInfo{State: types.ClosedResolved, By: "human", Surface: "slack", DeliveryID: " \t"}, false},
		{"rejected", &types.ClosedInfo{State: types.ClosedResolved, Choice: "reject", Text: "Do not ship.", By: "human", Surface: "slack", DeliveryID: "d-1"}, true},
		{"approved", &types.ClosedInfo{State: types.ClosedResolved, Choice: "approve", Text: "Ship this revision.", By: "human", Surface: "slack", DeliveryID: "d-1"}, true},
		{"empty human answer", &types.ClosedInfo{State: types.ClosedResolved, By: "human", Surface: "slack", DeliveryID: "d-1"}, true},
		{"auto answered", &types.ClosedInfo{State: types.ClosedAutoAnswered, Choice: "approve", By: "model", Surface: "slack", DeliveryID: "d-1"}, false},
		{"withdrawn", &types.ClosedInfo{State: types.ClosedWithdrawn, By: "human", Surface: "slack", DeliveryID: "d-1"}, false},
	}
}

func assertWorkerReceipt(t *testing.T, data []byte, closed *types.ClosedInfo, human, duplicate bool) {
	t.Helper()
	var message struct {
		Error  *rpcError `json:"error"`
		Result struct {
			Content           []content       `json:"content"`
			StructuredContent json.RawMessage `json:"structuredContent"`
			IsError           bool            `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(data, &message); err != nil {
		t.Fatal(err)
	}
	if message.Error != nil || message.Result.IsError || len(message.Result.Content) != 1 {
		t.Fatalf("failed tool response: %s", data)
	}
	if message.Result.Content[0].Text != string(message.Result.StructuredContent) {
		t.Fatalf("text and structured receipts differ: %s", data)
	}
	var result struct {
		Decision        *types.ClosedInfo `json:"decision"`
		ActionPerformed *bool             `json:"action_performed"`
		HumanResponse   *bool             `json:"human_response"`
		Duplicate       *bool             `json:"duplicate"`
	}
	if err := json.Unmarshal(message.Result.StructuredContent, &result); err != nil {
		t.Fatal(err)
	}
	if result.ActionPerformed == nil || *result.ActionPerformed || result.HumanResponse == nil || *result.HumanResponse != human {
		t.Fatalf("incorrect attribution or action flags: %s", data)
	}
	if duplicate && (result.Duplicate == nil || !*result.Duplicate) || !duplicate && result.Duplicate != nil {
		t.Fatalf("incorrect duplicate flag: %s", data)
	}
	got, _ := json.Marshal(result.Decision)
	want, _ := json.Marshal(closed)
	if !bytes.Equal(got, want) {
		t.Fatalf("decision changed: got %s, want %s", got, want)
	}
	for _, forbidden := range []string{"human_approval", "answer_token", "resolve_command", "worker-secret", "callback", "preferred_handle", "classes_claimed"} {
		if bytes.Contains(data, []byte(forbidden)) {
			t.Fatalf("worker receipt contains %q: %s", forbidden, data)
		}
	}
}

func TestServeWorkerReceipts(t *testing.T) {
	for _, tc := range receiptCases() {
		for _, name := range []string{"acdm_ask", "acdm_status", "gatekeeper_ask", "gatekeeper_status"} {
			for _, duplicate := range []bool{false, true} {
				t.Run(tc.name+"/"+name+"/duplicate="+map[bool]string{false: "false", true: "true"}[duplicate], func(t *testing.T) {
					client := &receiptClient{current: types.Escalation{ID: "node-1", State: types.StateClosed, Closed: tc.closed,
						Envelope: types.Envelope{Evidence: map[string]any{"answer_token": "worker-secret"}}}, duplicate: duplicate}
					args := `{"id":"node-1"}`
					ask := strings.HasSuffix(name, "_ask")
					if ask {
						args = `{"idempotency_key":"req-1","project":"default","question":"Proceed?","approval_requirement":"Release policy requires a fresh human decision.","kind":"deployment","classes_claimed":["user_visible"],"callback":{"type":"exec","argv":["never-run"]}}`
					}
					input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}`
					var output bytes.Buffer
					if err := Serve(t.Context(), strings.NewReader(input), &output, client, "test"); err != nil {
						t.Fatal(err)
					}
					assertWorkerReceipt(t, bytes.TrimSpace(output.Bytes()), tc.closed, tc.human, ask && duplicate)
					if ask && (client.submitted.ApprovalRequirement != "Release policy requires a fresh human decision." || client.submitted.Callback != nil || client.submitted.Kind != "deployment" || len(client.submitted.ClassesClaimed) != 1) {
						t.Fatalf("incorrect forwarded envelope: %+v", client.submitted)
					}
				})
			}
		}
	}
}

func TestServeWithdrawDoesNotReadOrAttributeHumanResponse(t *testing.T) {
	for _, name := range []string{"acdm_withdraw", "gatekeeper_withdraw"} {
		client := &receiptClient{}
		var output bytes.Buffer
		input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":{"id":"node-1"}}}`
		if err := Serve(t.Context(), strings.NewReader(input), &output, client, "test"); err != nil {
			t.Fatal(err)
		}
		assertWorkerReceipt(t, bytes.TrimSpace(output.Bytes()), nil, false, false)
		if client.withdraws != 1 || client.gets != 0 || !strings.Contains(output.String(), `"status":"withdrawn"`) {
			t.Fatalf("withdraw = %s, calls %+v", output.String(), client)
		}
	}
}

func TestServeRejectsWorkerControlTools(t *testing.T) {
	for _, name := range []string{"acdm_inbox", "acdm_resolve", "acdm_mode", "acdm_policy", "gatekeeper_resolve"} {
		var output bytes.Buffer
		input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":{}}}`
		if err := Serve(t.Context(), strings.NewReader(input), &output, nil, "test"); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(output.String(), `"message":"Unknown tool"`) {
			t.Fatalf("worker control tool %s callable: %s", name, output.String())
		}
	}
}
