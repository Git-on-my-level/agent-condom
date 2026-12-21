package cli

import (
	"context"
	"errors"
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
		if arg == "--file" || arg == "-file" {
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

func (c command) escalation(ctx context.Context, name string, args []string) (int, error) {
	args = normalizeWait(args)
	flags := c.flags(name)
	wait := waitFlag{Duration: api.MaxWait}
	maxArgs := 1
	minArgs := 0
	var file *string
	syntax := name + " [--file FILE | FILE] [--wait[=DURATION]]"
	if name == "await" {
		minArgs = 1
		syntax = "await ID [--wait[=DURATION]]"
	} else {
		file = flags.String("file", "", "envelope JSON file, or - for stdin")
	}
	if name == "submit" {
		wait.Duration = 0
	}
	flags.Var(&wait, "wait", "wait for a result, optionally with a duration")
	if err := parse(flags, args, minArgs, maxArgs, syntax); err != nil {
		return 2, err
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
			envelope, err = types.DecodeEnvelope(input)
			return err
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
		return escalationError(name, err)
	}
	if name == "submit" && wait.Duration == 0 {
		return 0, c.json(current)
	}
	current, err = api.Await(ctx, client, current, wait.Duration)
	if err != nil {
		return escalationError(name, err)
	}
	if err := c.json(current); err != nil {
		return 0, err
	}
	if current.State != types.StateClosed {
		fmt.Fprintf(c.Err, "Still pending. Run acdm await %q to check again.\n", current.ID)
		return 4, nil
	}
	if current.Closed == nil {
		return 1, errors.New("node returned a closed escalation without a result")
	}
	switch current.Closed.State {
	case types.ClosedAutoAnswered, types.ClosedResolved, types.ClosedAnsweredElsewhere:
		return 0, nil
	case types.ClosedBounced:
		return 3, nil
	case types.ClosedShadowed:
		outcome := "unknown"
		if current.Judged != nil {
			outcome = string(current.Judged.Outcome)
		}
		fmt.Fprintf(c.Err, "Shadow mode: acdm recorded what it would have decided (%s) but did not decide. Proceed as you would without acdm.\n", outcome)
		return 6, nil
	default:
		return 1, fmt.Errorf("escalation closed as %s", current.Closed.State)
	}
}

func escalationError(name string, err error) (int, error) {
	if errors.Is(err, api.ErrUnreachable) {
		return 5, errors.New(unreachableGuidance)
	}
	return 1, err
}

func (c command) resolve(ctx context.Context, args []string) (int, error) {
	flags := c.flags("resolve")
	var req api.DecideRequest
	flags.StringVar(&req.Token, "token", "", "answer token (defaults to ACDM_ANSWER_TOKEN)")
	flags.StringVar(&req.Choice, "choice", "", "selected choice")
	flags.StringVar(&req.Text, "text", "", "decision text")
	flags.StringVar(&req.Text, "decision", "", "decision text")
	flags.StringVar(&req.By, "by", "", "answer author")
	flags.StringVar(&req.Remember, "remember", "", "standing precedent text (default: record this decision as a precedent)")
	flags.IntVar(&req.RememberDays, "remember-days", 0, "precedent lifetime in days")
	noRemember := flags.Bool("no-remember", false, "do not record this decision as a precedent")
	if err := parse(flags, args, 1, 1, "resolve ID [--token TOKEN] (--choice CHOICE | --text TEXT)"); err != nil {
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

// cannotExecute reports that an auto-answer cannot be carried out by the
// asker. acdm sends the request to a human and records the correction.
func (c command) cannotExecute(ctx context.Context, args []string) (int, error) {
	flags := c.flags("cannot-execute")
	reason := flags.String("reason", "", "why the auto-answer cannot be carried out")
	if err := parse(flags, args, 1, 1, `cannot-execute ID --reason "WHY"`); err != nil {
		return 2, err
	}
	if strings.TrimSpace(*reason) == "" {
		return 2, errors.New("cannot-execute requires --reason")
	}
	client, err := c.client()
	if err != nil {
		return 0, err
	}
	result, err := client.CannotExecute(ctx, flags.Arg(0), *reason)
	if err != nil {
		return escalationError("cannot-execute", err)
	}
	return 0, c.json(result)
}

func (c command) action(ctx context.Context, name string, args []string) (int, error) {
	flags := c.flags(name)
	count, syntax := 1, "withdraw ID [--reason TEXT]"
	var reason string
	switch name {
	case "withdraw":
		flags.StringVar(&reason, "reason", "", "why the ask is being withdrawn")
	case "mode":
		count, syntax = 2, "mode PROJECT off|shadow|live"
	case "callback":
		count, syntax = 2, "callback retry|drop ID"
	}
	if err := parse(flags, args, count, count, syntax); err != nil {
		return 2, err
	}
	if name == "mode" {
		switch flags.Arg(1) {
		case config.ModeOff, config.ModeShadow, config.ModeLive:
		default:
			return 2, fmt.Errorf("usage: acdm %s", syntax)
		}
	}
	if name == "callback" && flags.Arg(0) != "retry" && flags.Arg(0) != "drop" {
		return 2, fmt.Errorf("usage: acdm %s", syntax)
	}
	client, err := c.client()
	if err != nil {
		return 0, err
	}
	switch name {
	case "mode":
		err = client.SetMode(ctx, flags.Arg(0), flags.Arg(1))
	case "callback":
		if flags.Arg(0) == "retry" {
			err = client.RetryCallback(ctx, flags.Arg(1))
		} else {
			err = client.DropCallback(ctx, flags.Arg(1))
		}
	default:
		err = client.WithdrawWithReason(ctx, flags.Arg(0), reason)
	}
	return 0, err
}
