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
	result := call(t.Context(), client, "gatekeeper_ask", json.RawMessage(askArgs))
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
	result, err := runTool(t.Context(), client, "gatekeeper_ask", json.RawMessage(askArgs), 5*time.Millisecond)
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
