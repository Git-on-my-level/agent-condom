package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"sort"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func (e *Engine) runCallbacks(ctx context.Context) error {
	callbacks, err := e.db.DueCallbacks(ctx)
	if err != nil {
		return err
	}
	var all error
	for _, c := range callbacks {
		if ctx.Err() != nil {
			return errors.Join(all, ctx.Err())
		}
		transient, runErr := e.execCallback(ctx, c.Payload)
		if ctx.Err() != nil {
			return errors.Join(all, ctx.Err())
		}
		if runErr == nil {
			err = e.db.CompleteCallback(ctx, c)
		} else {
			err = e.db.FailCallback(ctx, c, transient, runErr.Error(), e.opts.Config.Alerts.RepeatH)
		}
		if !errors.Is(err, store.ErrNotFound) {
			all = errors.Join(all, err)
		}
	}
	return all
}

func (e *Engine) execCallback(ctx context.Context, payload types.CallbackPayload) (transient bool, err error) {
	spec := payload.Escalation.Envelope.Callback
	if spec == nil {
		return false, errors.New("missing callback spec")
	}
	argv, env := spec.Argv, spec.Env
	if spec.Preset != "" {
		preset, ok := e.opts.CallbackPresets[spec.Preset]
		if !ok {
			return false, fmt.Errorf("unknown callback preset %q", spec.Preset)
		}
		if len(argv) == 0 {
			argv = preset.Argv
		}
		env = make(map[string]string, len(preset.Env)+len(spec.Env))
		maps.Copy(env, preset.Env)
		maps.Copy(env, spec.Env)
	}
	if len(argv) == 0 || argv[0] == "" {
		return false, errors.New("callback has no executable")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return false, err
	}

	callCtx, cancel := context.WithTimeout(ctx, e.opts.CallbackTimeout)
	defer cancel()
	cmd := exec.CommandContext(callCtx, argv[0], argv[1:]...)
	cmd.WaitDelay = time.Second
	cmd.Stdin = bytes.NewReader(append(body, '\n'))
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	cmd.Env = cmd.Environ()
	for _, key := range keys {
		cmd.Env = append(cmd.Env, key+"="+env[key])
	}
	err = cmd.Run()
	if err == nil {
		return false, nil
	}
	if callCtx.Err() != nil {
		return true, callCtx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode() == 10, fmt.Errorf("callback exited with status %d", exit.ExitCode())
	}
	return false, fmt.Errorf("start callback: %w", err)
}

func (e *Engine) runAlerts(ctx context.Context) error {
	due, err := e.db.DueAlerts(ctx)
	if err != nil {
		return err
	}
	var all error
	for _, a := range due {
		if a.Condition != store.AlertDeadCallback || len(a.ObjectIDs) == 0 {
			continue
		}
		c, err := e.db.GetCallback(ctx, a.ObjectIDs[0])
		if errors.Is(err, store.ErrNotFound) || (err == nil && c.Status != types.CallbackDead) {
			continue
		}
		if err != nil {
			all = errors.Join(all, err)
			continue
		}
		alert := AlertNotification{
			ID: a.ID, Condition: a.Condition, Packet: c.Payload.Escalation,
			CallbackID: c.CallbackID, Error: c.LastError,
		}
		if closed := alert.Packet.Closed; closed != nil {
			alert.AnswerText = closed.Text
			if alert.AnswerText == "" {
				alert.AnswerText = closed.Choice
			}
		} else if item, err := e.db.GetEscalation(ctx, alert.Packet.ID); err == nil && item.Closed != nil {
			alert.AnswerText = item.Closed.Text
			if alert.AnswerText == "" {
				alert.AnswerText = item.Closed.Choice
			}
		}
		if a.LastAlertAt != nil {
			alert.ID += ":" + a.LastAlertAt.Format(time.RFC3339Nano)
		}
		if err := e.notify(ctx, alert); err != nil {
			all = errors.Join(all, err)
			continue
		}
		if err := e.db.MarkAlertSent(ctx, a.ID); !errors.Is(err, store.ErrNotFound) {
			all = errors.Join(all, err)
		}
	}
	return all
}
