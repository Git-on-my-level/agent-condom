//go:build wasip1

// This bridge is compiled against the unmodified upstream revision pinned in
// upstream.ts, not against the retained fork's older Go packages.
package main

import (
	"encoding/json"
	"fmt"
	"time"
	"unsafe"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/judge"
	"github.com/Git-on-my-level/agent-condom/internal/policy"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

type request struct {
	Policy   string             `json:"policy"`
	Envelope types.Envelope     `json:"envelope"`
	Raw      *types.JudgeOutput `json:"raw"`
	Now      time.Time          `json:"now"`
	Bypass   bool               `json:"bypass"`
}

type response struct {
	Analysis   policy.Analysis         `json:"analysis"`
	Judgment   types.Judged            `json:"judgment"`
	Classes    []policy.Class          `json:"classes"`
	Thresholds []policy.MoneyThreshold `json:"thresholds"`
	Prompt     string                  `json:"prompt"`
}

func evaluate(data []byte) ([]byte, error) {
	var input request
	if err := json.Unmarshal(data, &input); err != nil {
		return nil, err
	}
	switch input.Policy {
	case "minimal", "swe-ops", "homelab":
	default:
		return nil, fmt.Errorf("unsupported built-in policy %q; configured authority requires Go MCP", input.Policy)
	}
	p, err := policy.Load(config.ProjectConfig{Extends: "builtin:" + input.Policy})
	if err != nil {
		return nil, err
	}
	a := policy.Analyze(input.Envelope, p, input.Now)
	j := policy.Normalize(input.Envelope, input.Raw, a, types.OutcomeEscalate, input.Bypass)
	prompt, err := judge.RenderPrompt("", input.Envelope, a, p, input.Now, nil)
	if err != nil {
		return nil, err
	}
	return json.Marshal(response{a, j, p.Classes(), p.Thresholds(), prompt})
}

// Buffers are owned by Go and remain live until the next call. The synchronous
// host copies the output before allowing another request into this instance.
var inputBuffer, outputBuffer []byte

//go:wasmexport allocate
func allocate(size uint32) uint32 {
	if size == 0 || size > 128*1024 {
		return 0
	}
	inputBuffer = make([]byte, size)
	return uint32(uintptr(unsafe.Pointer(&inputBuffer[0])))
}

//go:wasmexport evaluate
func evaluateExport() uint64 {
	result, err := evaluate(inputBuffer)
	if err != nil {
		result, _ = json.Marshal(struct {
			Error string `json:"error"`
		}{err.Error()})
	}
	outputBuffer = result
	return uint64(uintptr(unsafe.Pointer(&outputBuffer[0])))<<32 | uint64(len(outputBuffer))
}

func main() {}
