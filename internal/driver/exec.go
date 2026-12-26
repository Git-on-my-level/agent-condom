// Package driver implements the local surface adapters.
package driver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"syscall"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const defaultTimeout = 30 * time.Second

// CommandRunner runs argv without a shell and returns stdout, including on
// failure. Implementations must honor context cancellation.
type CommandRunner func(ctx context.Context, argv []string, stdin io.Reader) ([]byte, error)

// RunCommand runs a command in a fresh process group. Canceling the context
// kills the whole group, including subprocesses holding stdout open.
func RunCommand(ctx context.Context, argv []string, stdin io.Reader) ([]byte, error) {
	if len(argv) == 0 || argv[0] == "" {
		return nil, fmt.Errorf("%w: command argv is empty", types.ErrPermanent)
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdin = stdin
	var stdout bytes.Buffer
	var stderr cappedBuffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return killGroup(cmd.Process.Pid)
	}
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	err := cmd.Wait()
	_ = killGroup(cmd.Process.Pid)
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		exitErr.Stderr = stderr.buf.Bytes()
	}
	return stdout.Bytes(), err
}

func killGroup(pid int) error {
	if pid <= 0 {
		return nil
	}
	err := syscall.Kill(-pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

const maxStderrBytes = 64 << 10

type cappedBuffer struct {
	buf bytes.Buffer
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if remain := maxStderrBytes - b.buf.Len(); remain > 0 {
		if len(p) > remain {
			_, _ = b.buf.Write(p[:remain])
		} else {
			_, _ = b.buf.Write(p)
		}
	}
	return len(p), nil
}

type command struct {
	argv    []string
	runner  CommandRunner
	timeout time.Duration
}

func newCommand(argv []string, runner CommandRunner, timeout time.Duration) command {
	if runner == nil {
		runner = RunCommand
	}
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	return command{argv: slices.Clone(argv), runner: runner, timeout: timeout}
}

func (c command) run(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	body, err := c.runner(ctx, slices.Concat(c.argv, args), stdin)
	if err != nil && ctx.Err() != nil {
		return body, fmt.Errorf("%w: %w", types.ErrUncertain, ctx.Err())
	}
	return body, err
}

// ExecDriver invokes the configured command with one JSON request per verb.
type ExecDriver struct {
	cmd     command
	options map[string]any
}

func NewExecDriver(argv []string, timeout time.Duration) (*ExecDriver, error) {
	if len(argv) == 0 || argv[0] == "" {
		return nil, fmt.Errorf("exec driver requires argv")
	}
	return &ExecDriver{cmd: newCommand(argv, nil, timeout)}, nil
}

func (d *ExecDriver) call(ctx context.Context, verb string, req, out any) error {
	input, err := jsonInput(req)
	if err != nil {
		return fmt.Errorf("%w: encode %s request", types.ErrPermanent, verb)
	}
	body, err := d.cmd.run(ctx, input, verb)
	if err != nil {
		switch {
		case errors.Is(err, types.ErrUncertain):
			if verb != "deliver" && verb != "withdraw" {
				return fmt.Errorf("%w: exec %s timed out", types.ErrTransient, verb)
			}
			return err
		case exitCode(err) == 10:
			return fmt.Errorf("%w: exec %s exited 10", types.ErrTransient, verb)
		default:
			return fmt.Errorf("%w: exec %s failed (exit %d)", types.ErrPermanent, verb, exitCode(err))
		}
	}
	if err := json.Unmarshal(body, out); err != nil {
		return invalidResponse(verb)
	}
	return nil
}

func exitCode(err error) int {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}

func invalidResponse(verb string) error {
	if verb == "deliver" {
		return fmt.Errorf("%w: invalid %s response", types.ErrUncertain, verb)
	}
	return fmt.Errorf("%w: invalid %s response", types.ErrTransient, verb)
}

func (d *ExecDriver) Deliver(ctx context.Context, req types.DeliverRequest) (types.DeliverResponse, error) {
	req.Options = mergeOptions(d.options, req.Options)
	var out types.DeliverResponse
	err := d.call(ctx, "deliver", req, &out)
	if err == nil && out.Status != types.DeliveryDeferred &&
		(out.Status != types.DeliveryDelivered || out.Handle == "") {
		err = invalidResponse("deliver")
	}
	return out, err
}

func (d *ExecDriver) Find(ctx context.Context, req types.FindRequest) (types.FindResponse, error) {
	req.Options = mergeOptions(d.options, req.Options)
	var out map[string]json.RawMessage
	if err := d.call(ctx, "find", req, &out); err != nil {
		return types.FindResponse{}, err
	}
	var result types.FindResponse
	if json.Unmarshal(out["handle"], &result.Handle) != nil || (result.Handle != nil && *result.Handle == "") {
		return types.FindResponse{}, invalidResponse("find")
	}
	return result, nil
}

func (d *ExecDriver) Withdraw(ctx context.Context, req types.WithdrawRequest) error {
	req.Options = mergeOptions(d.options, req.Options)
	var out types.WithdrawResponse
	err := d.call(ctx, "withdraw", req, &out)
	if err == nil && !out.OK {
		return invalidResponse("withdraw")
	}
	return err
}

func (d *ExecDriver) OpenCount(ctx context.Context, req types.OpenCountRequest) (types.OpenCountResponse, error) {
	req.Options = mergeOptions(d.options, req.Options)
	var out struct{ Open *int }
	err := d.call(ctx, "open_count", req, &out)
	if err != nil {
		return types.OpenCountResponse{}, err
	}
	if out.Open == nil || *out.Open < 0 {
		return types.OpenCountResponse{}, invalidResponse("open_count")
	}
	return types.OpenCountResponse{Open: *out.Open}, nil
}

func (d *ExecDriver) Poll(ctx context.Context, req types.PollRequest) (types.PollResponse, error) {
	req.Options = mergeOptions(d.options, req.Options)
	var out types.PollResponse
	err := d.call(ctx, "poll", req, &out)
	return out, err
}

var _ types.Driver = (*ExecDriver)(nil)
