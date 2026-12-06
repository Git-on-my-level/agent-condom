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
	polls    []time.Duration
	deadline time.Time
	closeOn  int
}

func (*askingClient) Submit(context.Context, types.Envelope) (types.Escalation, bool, error) {
	return types.Escalation{ID: "node-1", State: types.StateDelivered}, true, nil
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
	client := new(askingClient)
	result, err := runTool(t.Context(), client, "acdm_ask", json.RawMessage(askArgs), 5*time.Millisecond)
	data, marshalErr := json.Marshal(result)
	if err != nil || marshalErr != nil || string(data) != `{"id":"node-1","status":"pending"}` {
		t.Fatalf("pending result = %s, %v, %v", data, err, marshalErr)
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
				Name        string `json:"name"`
				Description string `json:"description"`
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
