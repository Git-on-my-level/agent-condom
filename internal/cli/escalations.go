package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/api"
	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

// normalizeWait folds "--wait 5s" into "--wait=5s". The flag is boolean so a
// bare "--wait" keeps meaning the default wait; a following duration or
// true/false is taken as its value. Values of --file and everything after "--"
// are left alone.
func normalizeWait(args []string) []string {
	out := make([]string, 0, len(args))
	valueNext := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return append(out, args[i:]...)
		}
		if valueNext {
			valueNext = false
			out = append(out, arg)
			continue
		}
		if (arg == "--wait" || arg == "-wait") && i+1 < len(args) && isWaitValue(args[i+1]) {
			out = append(out, arg+"="+args[i+1])
			i++
			continue
		}
		switch arg {
		case "--file", "-file", "--url", "-url", "--token-env", "-token-env", "--output", "-output":
			valueNext = true
		}
		out = append(out, arg)
	}
	return out
}

func isWaitValue(value string) bool {
	if value == "true" || value == "false" {
		return true
	}
	_, err := time.ParseDuration(value)
	return err == nil
}

func (c *command) escalation(ctx context.Context, name string, args []string) (int, error) {
	args = normalizeWait(args)
	flags := c.askFlags(name)
	wait := waitFlag{Duration: api.MaxWait}
	maxArgs := 1
	minArgs := 0
	var file *string
	var template, noWait bool
	if name == "await" {
		minArgs = 1
	} else {
		file = flags.String("file", "", "envelope JSON file, or - for stdin")
	}
	switch name {
	case "ask":
		flags.BoolVar(&template, "template", false, "print an envelope to fill in")
		flags.BoolVar(&noWait, "no-wait", false, "return once the ask is admitted")
	case "submit":
		wait.Duration = 0
	}
	flags.Var(&wait, "wait", "wait for a result, optionally with a duration")
	if err := c.parse(flags, args, minArgs, maxArgs); err != nil {
		return 2, err
	}
	if template {
		_, err := fmt.Fprintln(c.Out, envelopeTemplate)
		return 0, err
	}
	if noWait {
		waited := false
		flags.Visit(func(f *flag.Flag) { waited = waited || f.Name == "wait" })
		if waited {
			return 2, errors.New("--no-wait cannot be combined with --wait")
		}
	}
	if name == "submit" && wait.Duration == 0 {
		noWait = true
	}

	var envelope types.Envelope
	if name != "await" {
		path := *file
		if flags.NArg() == 1 {
			if path != "" {
				return 2, errors.New("give one envelope file")
			}
			path = flags.Arg(0)
		}
		err := c.input(path, func(input io.Reader) error {
			var err error
			if envelope, err = types.DecodeEnvelope(input); err != nil {
				return err
			}
			return envelope.ResolveAttachmentPaths()
		})
		if err != nil {
			return 2, err
		}
	}

	client, err := c.client()
	if err != nil {
		return 0, err
	}
	var current types.Escalation
	if name == "await" {
		current, err = client.Get(ctx, flags.Arg(0), 0)
	} else {
		current, _, err = client.Submit(ctx, envelope)
	}
	if err != nil {
		return escalationError(err)
	}
	if noWait && current.State != types.StateClosed {
		result := admission{
			Status: "admitted_pending", ID: current.ID, Project: current.Project, Mode: current.Mode,
			State: current.State, Next: "acdm await " + current.ID,
		}
		if name == "submit" {
			result.Deprecated = "use acdm ask --no-wait"
		}
		return 0, c.json(result)
	}
	id := current.ID
	current, err = api.Await(ctx, client, current, wait.Duration)
	if err != nil {
		code, err := escalationError(err)
		if name != "await" {
			// The ask was admitted; only waiting for it failed.
			err = failure{error: err, next: "acdm await " + id, sent: true}
		}
		return code, err
	}
	result := outcome{Escalation: current}
	code := 0
	switch {
	case current.State != types.StateClosed:
		code = 4
		result.Note = "Still pending. This is not approval."
		result.Next = "acdm await " + current.ID
	case current.Closed == nil:
		return 1, errors.New("node returned a closed escalation without a result")
	default:
		switch current.Closed.State {
		case types.ClosedAutoAnswered, types.ClosedResolved, types.ClosedAnsweredElsewhere:
		case types.ClosedBounced:
			code = 3
		case types.ClosedShadowed:
			code = 6
			judged := "unknown"
			if current.Judged != nil {
				judged = string(current.Judged.Outcome)
			}
			result.Note = fmt.Sprintf("Shadow mode: acdm recorded what it would have decided (%s) but did not decide. Proceed as you would without acdm.", judged)
		default:
			code = 1
			result.Note = fmt.Sprintf("Closed as %s without a decision. This is not approval.", current.Closed.State)
		}
	}
	return code, c.json(result)
}

// admission is the result of an ask that did not wait. Approved is always
// false: a stored ask has no decision yet.
type admission struct {
	Status     string                `json:"status"`
	Approved   bool                  `json:"approved"`
	ID         string                `json:"id"`
	Project    string                `json:"project"`
	Mode       string                `json:"mode"`
	State      types.EscalationState `json:"state"`
	Next       string                `json:"next"`
	Deprecated string                `json:"deprecated,omitempty"`
}

// outcome is an escalation with guidance for results that carry no decision.
type outcome struct {
	types.Escalation
	Note string `json:"note,omitempty"`
	Next string `json:"next,omitempty"`
}

func escalationError(err error) (int, error) {
	if errors.Is(err, api.ErrUnreachable) {
		return 5, unreachableAsk{err}
	}
	return 1, err
}

// unreachableAsk replaces the dial error with what the asker should do.
type unreachableAsk struct{ error }

func (unreachableAsk) Error() string   { return unreachableGuidance }
func (e unreachableAsk) Unwrap() error { return e.error }

func (c *command) resolve(ctx context.Context, args []string) (int, error) {
	if len(args) == 0 {
		return 0, flag.ErrHelp
	}
	flags := c.nodeFlags("resolve")
	var req api.DecideRequest
	flags.StringVar(&req.Token, "token", "", "answer token (defaults to ACDM_ANSWER_TOKEN)")
	flags.StringVar(&req.Choice, "choice", "", "selected choice")
	flags.StringVar(&req.Text, "text", "", "decision text")
	flags.StringVar(&req.Text, "decision", "", "decision text")
	flags.StringVar(&req.By, "by", "", "answer author")
	flags.StringVar(&req.Remember, "remember", "", "standing precedent text (default: record this decision as a precedent)")
	flags.IntVar(&req.RememberDays, "remember-days", 0, "precedent lifetime in days")
	flags.BoolVar(&req.AllowOneTime, "allow-one-time", false, "override one-time approval refusal on explicit --remember")
	noRemember := flags.Bool("no-remember", false, "do not record this decision as a precedent")
	if err := c.parse(flags, args, 1, 1); err != nil {
		return 2, err
	}
	req.ID = flags.Arg(0)
	if req.Token == "" {
		req.Token = os.Getenv("ACDM_ANSWER_TOKEN")
	}
	if strings.TrimSpace(req.Token) == "" {
		return 2, errors.New("resolve requires --token or ACDM_ANSWER_TOKEN")
	}
	if strings.TrimSpace(req.Choice) == "" && strings.TrimSpace(req.Text) == "" {
		return 2, errors.New("resolve requires --choice or --text")
	}
	if *noRemember && (strings.TrimSpace(req.Remember) != "" || req.RememberDays != 0) {
		return 2, errors.New("--no-remember cannot be combined with --remember or --remember-days")
	}
	if req.RememberDays < 0 {
		return 2, errors.New("--remember-days must be a positive number of days")
	}
	if !*noRemember && strings.TrimSpace(req.Remember) == "" {
		req.Remember = types.RememberAuto
	}
	client, err := c.client()
	if err != nil {
		return 0, err
	}
	result, err := client.Decide(ctx, req)
	if err != nil {
		return 0, err
	}
	return 0, c.json(result)
}

func (c *command) action(ctx context.Context, name string, args []string) (int, error) {
	flags := c.nodeFlags(name)
	if len(args) == 0 {
		return 0, flag.ErrHelp
	}
	count := 2
	var reason string
	var reply api.ReplyRequest
	if name == "reply" {
		count = 1
		flags.StringVar(&reply.Body, "text", "", "agent reply")
		flags.Int64Var(&reply.Version, "version", 0, "expected Desk thread version")
	}
	if name == "withdraw" {
		count = 1
		flags.StringVar(&reason, "reason", "", "why the ask is being withdrawn")
	}
	if err := c.parse(flags, args, count, count); err != nil {
		return 2, err
	}
	target, value := flags.Arg(0), flags.Arg(1)
	if name == "reply" && (strings.TrimSpace(reply.Body) == "" || reply.Version < 0) {
		return 2, errors.New("reply requires --text and a nonnegative --version")
	}
	if name == "mode" {
		switch value {
		case config.ModeOff, config.ModeShadow, config.ModeLive:
		default:
			return 2, fmt.Errorf("unknown mode %q: use off, shadow or live", value)
		}
	}
	if name == "callback" && target != "retry" && target != "drop" {
		return 2, fmt.Errorf("unknown callback action %q: use retry or drop", target)
	}
	client, err := c.client()
	if err != nil {
		return 0, err
	}
	var result map[string]string
	var text string
	switch name {
	case "reply":
		err = client.Reply(ctx, target, reply)
		result = map[string]string{"status": "replied", "id": target}
		text = target + " reply sent"
	case "mode":
		err = client.SetMode(ctx, target, value)
		result = map[string]string{"status": "mode_set", "project": target, "mode": value}
		text = target + " is now " + value
	case "callback":
		status := "retry_scheduled"
		if target == "retry" {
			err = client.RetryCallback(ctx, value)
		} else {
			status = "dropped"
			err = client.DropCallback(ctx, value)
		}
		result = map[string]string{"status": status, "callback_id": value}
		text = value + " " + strings.ReplaceAll(status, "_", " ")
	default:
		err = client.WithdrawWithReason(ctx, target, reason)
		result = map[string]string{"status": "withdrawn", "id": target}
		text = target + " withdrawn"
	}
	if err != nil {
		return 0, err
	}
	return 0, c.confirm(result, text)
}
