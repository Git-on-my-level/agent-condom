// Package mcp serves the local escalation tools over JSON-RPC 2.0 stdio.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/api"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const askWait = 50 * time.Second

type Client interface {
	api.Getter
	Submit(context.Context, types.Envelope) (types.Escalation, bool, error)
	Withdraw(context.Context, string) error
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

const idSchema = `{"type":"object","required":["id"],"properties":{"id":{"type":"string","minLength":1}},"additionalProperties":false}`

var toolList = []tool{
	{"gatekeeper_ask", "Submit an escalation and wait up to 50 seconds for a decision.", json.RawMessage(`{
		"type":"object",
		"required":["idempotency_key","project","question"],
		"properties":{
			"idempotency_key":{"type":"string","minLength":1,"maxLength":256},
			"project":{"type":"string","minLength":1},
			"question":{"type":"string","minLength":1},
			"kind":{"type":"string"},
			"subject":{"type":"object"},
			"asker":{"type":"object"},
			"recommendation":{"type":"string"},
			"default":{"type":"string"},
			"deadline":{"type":"string","format":"date-time"},
			"evidence":{"type":"object"},
			"classes_claimed":{"type":"array","items":{"type":"string"}},
			"p0":{"type":"boolean"},
			"supersedes":{"type":"string"},
			"preferred_handle":{"type":"string"}
		},
		"additionalProperties":false
	}`)},
	{"gatekeeper_status", "Read an escalation's current state and decision.", json.RawMessage(idSchema)},
	{"gatekeeper_withdraw", "Cancel an open escalation.", json.RawMessage(idSchema)},
}

type content struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolResult struct {
	Content           []content `json:"content"`
	StructuredContent any       `json:"structuredContent,omitempty"`
	IsError           bool      `json:"isError,omitempty"`
}

type escalationResult struct {
	ID       string                `json:"id"`
	Status   string                `json:"status"`
	State    types.EscalationState `json:"state,omitempty"`
	Decision *types.ClosedInfo     `json:"decision,omitempty"`
	Missing  []string              `json:"missing,omitempty"`
}

// Serve reads and writes one JSON-RPC message per line. It returns when input
// closes, a write fails, or ctx is canceled between messages.
func Serve(ctx context.Context, input io.Reader, output io.Writer, client Client, version string) error {
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, types.MaxEnvelopeBytes), 128*1024)
	encoder := json.NewEncoder(output)
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		result := dispatch(ctx, line, client, version)
		if result != nil {
			if err := encoder.Encode(result); err != nil {
				return err
			}
		}
	}
	return scanner.Err()
}

func dispatch(ctx context.Context, line []byte, client Client, version string) *response {
	result := &response{JSONRPC: "2.0", ID: json.RawMessage("null")}
	fail := func(code int, message string) *response {
		result.Error = &rpcError{Code: code, Message: message}
		return result
	}
	if !json.Valid(line) {
		return fail(-32700, "Parse error")
	}
	var req request
	if json.Unmarshal(line, &req) != nil || req.JSONRPC != "2.0" || req.Method == "" {
		return fail(-32600, "Invalid Request")
	}
	if len(req.ID) == 0 {
		return nil
	}
	switch req.ID[0] {
	case '"', '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9', 'n':
		result.ID = req.ID
	default:
		return fail(-32600, "Invalid Request")
	}

	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.ProtocolVersion == "" {
			return fail(-32602, "protocolVersion is required")
		}
		switch params.ProtocolVersion {
		case "2024-11-05", "2025-03-26", "2025-06-18":
		default:
			params.ProtocolVersion = "2025-06-18"
		}
		result.Result = map[string]any{
			"protocolVersion": params.ProtocolVersion,
			"capabilities":    map[string]any{"tools": struct{}{}},
			"serverInfo":      map[string]string{"name": "acdm", "version": version},
		}
	case "ping":
		result.Result = struct{}{}
	case "tools/list":
		result.Result = map[string]any{"tools": toolList}
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.Name == "" {
			return fail(-32602, "tool name and arguments are required")
		}
		switch params.Name {
		case "gatekeeper_ask", "gatekeeper_status", "gatekeeper_withdraw":
			result.Result = call(ctx, client, params.Name, params.Arguments)
		default:
			return fail(-32602, "Unknown tool")
		}
	default:
		return fail(-32601, "Method not found")
	}
	return result
}

func call(ctx context.Context, client Client, name string, args json.RawMessage) toolResult {
	result, err := runTool(ctx, client, name, args, askWait)
	if err == nil {
		data, marshalErr := json.Marshal(result)
		if marshalErr == nil {
			return toolResult{
				Content:           []content{{Type: "text", Text: string(data)}},
				StructuredContent: result,
			}
		}
		err = marshalErr
	}
	return toolResult{Content: []content{{Type: "text", Text: err.Error()}}, IsError: true}
}

func runTool(ctx context.Context, client Client, name string, args json.RawMessage, wait time.Duration) (escalationResult, error) {
	if name == "gatekeeper_ask" {
		var envelope types.Envelope
		if err := json.Unmarshal(args, &envelope); err != nil {
			return escalationResult{}, err
		}
		envelope.Callback = nil
		if err := envelope.Validate(); err != nil {
			return escalationResult{}, err
		}
		current, _, err := client.Submit(ctx, envelope)
		if err != nil {
			return escalationResult{}, err
		}
		current, err = api.Await(ctx, client, current, wait)
		if err != nil {
			return escalationResult{}, err
		}
		if current.State != types.StateClosed {
			return escalationResult{ID: current.ID, Status: "pending"}, nil
		}
		return toolEscalation(current), nil
	}

	var target struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(args, &target); err != nil || target.ID == "" {
		return escalationResult{}, fmt.Errorf("id is required")
	}
	if name == "gatekeeper_withdraw" {
		if err := client.Withdraw(ctx, target.ID); err != nil {
			return escalationResult{}, err
		}
		return escalationResult{ID: target.ID, Status: "withdrawn", State: types.StateClosed}, nil
	}
	current, err := client.Get(ctx, target.ID, 0)
	if err != nil {
		return escalationResult{}, err
	}
	return toolEscalation(current), nil
}

func toolEscalation(current types.Escalation) escalationResult {
	result := escalationResult{ID: current.ID, State: current.State, Status: "pending"}
	if current.Closed != nil {
		result.Status = string(current.Closed.State)
		result.Decision = current.Closed
		if current.Judged != nil {
			result.Missing = current.Judged.Missing
		}
	}
	return result
}
