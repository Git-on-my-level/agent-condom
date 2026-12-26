package mcp

import (
	"strings"
	"testing"
)

func TestNewHTTPHandlerRejectsEmptyHostnameOrigin(t *testing.T) {
	token := strings.Repeat("a", 32)
	for _, origin := range []string{"https://:443", "https://acdm.example.com?", "https://user@acdm.example.com"} {
		if _, err := NewHTTPHandler(nil, "test", token, origin); err == nil {
			t.Errorf("NewHTTPHandler(%q) unexpectedly succeeded", origin)
		}
	}
}
