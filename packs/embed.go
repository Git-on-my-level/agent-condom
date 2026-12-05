// Package packs contains the built-in policy definitions and judge prompt.
package packs

import (
	"embed"
	"fmt"
	"strings"
)

//go:embed *.toml
var definitions embed.FS

//go:embed default_judge_prompt.md
var defaultJudgePrompt string

// Read returns a named built-in policy definition.
func Read(name string) ([]byte, error) {
	file, ok := strings.CutPrefix(name, "builtin:")
	if !ok || strings.ContainsAny(file, "/\\") {
		return nil, fmt.Errorf("unknown policy pack %q", name)
	}
	data, err := definitions.ReadFile(file + ".toml")
	if err != nil {
		return nil, fmt.Errorf("unknown policy pack %q", name)
	}
	return data, nil
}

// DefaultJudgePrompt returns the embedded Go text template.
func DefaultJudgePrompt() string { return defaultJudgePrompt }
