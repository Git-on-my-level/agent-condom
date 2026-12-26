package judge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"
)

const maxCommandOutput = 1 << 20

type commandOutput struct {
	buffer bytes.Buffer
}

func (o *commandOutput) Write(p []byte) (int, error) {
	if o.buffer.Len()+len(p) > maxCommandOutput {
		return 0, errors.New("command output exceeds 1 MiB")
	}
	return o.buffer.Write(p)
}

func execute(ctx context.Context, argv []string, env map[string]string, input string, timeout time.Duration) (string, error) {
	if len(argv) == 0 || argv[0] == "" {
		return "", errors.New("command argv is empty")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killGroup(cmd.Process.Pid) }
	// A child can inherit the pipes after the leader exits. Bound the pipe
	// drain too, then kill any processes still in the command's group.
	cmd.WaitDelay = 100 * time.Millisecond
	if len(env) > 0 {
		cmd.Env = cmd.Environ()
		for _, key := range slices.Sorted(maps.Keys(env)) {
			cmd.Env = append(cmd.Env, key+"="+env[key])
		}
	}
	var stdout commandOutput
	cmd.Stdin, cmd.Stdout = strings.NewReader(input), &stdout
	if err := cmd.Start(); err != nil {
		return "", err
	}
	err := cmd.Wait()
	cleanup := killGroup(cmd.Process.Pid)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", err
	}
	if cleanup != nil {
		return "", fmt.Errorf("clean up command group: %w", cleanup)
	}
	return stdout.buffer.String(), nil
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
