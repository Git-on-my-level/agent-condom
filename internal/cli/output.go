package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Git-on-my-level/agent-condom/internal/api"
)

const maxErrorBytes = 300

// failure overrides how fail reports an error.
type failure struct {
	error
	code string
	next string
	// sent marks a write that already took effect before the error.
	sent bool
}

func (f failure) Unwrap() error { return f.error }

type errorLine struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
	WriteSent bool   `json:"write_sent"`
	Next      string `json:"next,omitempty"`
}

// writes lists the commands that change node state over the API.
var writes = map[string]bool{
	"ask": true, "submit": true, "resolve": true, "reply": true, "withdraw": true, "mode": true,
	"callback": true, "rule add": true, "rule expire": true,
}

func (c *command) fail(exit int, err error) {
	line := errorLine{Code: "failed", Message: err.Error()}
	help := strings.TrimSpace("acdm help " + c.topic)
	var response *api.HTTPError
	var transport *url.Error
	switch {
	case exit == 2:
		line.Code, line.Next = "usage", help
	case errors.Is(err, api.ErrUnreachable):
		line.Code, line.Retryable, line.Next = "unreachable", true, "acdm doctor"
		if c.nodeURL() != "" {
			line.Next = "acdm status"
		}
	case errors.As(err, &response):
		line.WriteSent = writes[c.topic] && response.StatusCode >= 500
		line.Next = help
		switch response.StatusCode {
		case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
			line.Code = "invalid"
		case http.StatusUnauthorized, http.StatusForbidden:
			line.Code = "forbidden"
		case http.StatusNotFound:
			line.Code = "not_found"
		case http.StatusConflict:
			line.Code = "conflict"
		case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			line.Code, line.Next = "unavailable", "acdm status"
			line.Retryable = c.repeatable()
		default:
			line.Code, line.Next = "server_error", "acdm status"
		}
	case errors.As(err, &transport), errors.Is(err, context.DeadlineExceeded), errors.Is(err, io.ErrUnexpectedEOF):
		line.Code, line.Next = "transport", "acdm status"
		if writes[c.topic] {
			line.Code, line.WriteSent = "outcome_unknown", true
		}
		line.Retryable = c.repeatable()
	case errors.Is(err, fs.ErrNotExist):
		line.Code, line.Next = "not_found", help
	}
	var detail failure
	if errors.As(err, &detail) {
		if detail.code != "" {
			line.Code = detail.code
		}
		if detail.next != "" {
			line.Next = detail.next
		}
		line.WriteSent = line.WriteSent || detail.sent
	}
	writeErrorLine(c.Err, line)
}

// repeatable reports whether sending the command again is harmless. Asks carry
// an idempotency key; other writes could apply twice or report a conflict.
func (c *command) repeatable() bool {
	return !writes[c.topic] || c.topic == "ask" || c.topic == "submit"
}

func (c *command) warn(message string) {
	writeErrorLine(c.Err, errorLine{Code: "warning", Message: message})
}

// writeErrorLine shortens the message, then drops next, to fit maxErrorBytes.
func writeErrorLine(w io.Writer, line errorLine) {
	line.Message = strings.Join(strings.Fields(line.Message), " ")
	encoded := encodeJSON(line)
	for len(encoded) > maxErrorBytes {
		runes := []rune(strings.TrimSuffix(line.Message, "…"))
		switch {
		case len(runes) > 0:
			line.Message = string(runes[:max(0, len(runes)-max(1, (len(encoded)-maxErrorBytes)/4))]) + "…"
		case line.Next != "":
			line.Next = ""
		default:
			_, _ = w.Write(encoded)
			return
		}
		encoded = encodeJSON(line)
	}
	_, _ = w.Write(encoded)
}

func encodeJSON(value any) []byte {
	var b strings.Builder
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(value) // errorLine holds only strings and booleans.
	return []byte(b.String())
}

func (c *command) json(value any) error {
	encoder := json.NewEncoder(c.Out)
	encoder.SetEscapeHTML(false)
	if c.format == "text" {
		encoder.SetIndent("", "  ")
	}
	return encoder.Encode(value)
}

// confirm prints the result of a write that returns no record of its own.
func (c *command) confirm(value any, text string) error {
	if c.format == "text" {
		_, err := fmt.Fprintln(c.Out, text)
		return err
	}
	return c.json(value)
}

// outputFlags registers the output format flags. A command that already uses
// --text for its own value keeps it, and takes --output text instead.
func (c *command) outputFlags(flags *flag.FlagSet) {
	set := func(format string) func(string) error {
		return func(value string) error {
			on, err := strconv.ParseBool(value)
			if on {
				c.format = format
			}
			return err
		}
	}
	flags.BoolFunc("json", "", set("json"))
	if c.topic != "reply" && c.topic != "resolve" && c.topic != "rule add" {
		flags.BoolFunc("text", "", set("text"))
	}
	flags.Func("output", "", func(value string) error {
		if value != "json" && value != "text" {
			return errors.New("use json or text")
		}
		c.format = value
		return nil
	})
}
