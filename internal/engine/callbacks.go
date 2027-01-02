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
	"strings"
	"syscall"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/driver"
	"github.com/Git-on-my-level/agent-condom/internal/store"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

var callbackFinished func()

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
		if callbackFinished != nil {
			callbackFinished()
		}
		if runErr == nil {
			commitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			err = e.db.CompleteCallback(commitCtx, c)
			cancel()
		} else if ctx.Err() != nil {
			return errors.Join(all, ctx.Err())
		} else {
			err = e.db.FailCallback(ctx, c, transient, runErr.Error(), e.opts.Config.Alerts.RepeatH)
		}
		if !errors.Is(err, store.ErrNotFound) {
			all = errors.Join(all, err)
		}
		if ctx.Err() != nil {
			return errors.Join(all, ctx.Err())
		}
	}
	return all
}

func (e *Engine) markAlertSent(ctx context.Context, id string) error {
	commitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return e.db.MarkAlertSent(commitCtx, id)
}

func (e *Engine) execCallback(ctx context.Context, payload types.CallbackPayload) (transient bool, err error) {
	spec := payload.Escalation.Envelope.Callback
	if spec == nil {
		return false, errors.New("missing callback spec")
	}
	if spec.Type == "multica" {
		err := driver.NotifyMultica(ctx, payload)
		return err != nil && !errors.Is(err, types.ErrPermanent), err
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
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killProcessGroup(cmd.Process) }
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
	if err = cmd.Start(); err == nil {
		err = cmd.Wait()
		_ = killProcessGroup(cmd.Process)
	}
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

func (e *Engine) syncBreakerAlerts(ctx context.Context) error {
	deferred, err := e.db.ListDeferredByChannel(ctx)
	if err != nil {
		return err
	}
	existing, err := e.db.ListAlerts(ctx)
	if err != nil {
		return err
	}
	var all error
	repeatH := e.opts.Config.Alerts.RepeatH
	channels := make([]string, 0, len(deferred))
	for ch := range deferred {
		channels = append(channels, ch)
	}
	sort.Strings(channels)
	for _, ch := range channels {
		all = errors.Join(all, e.db.OpenAlert(ctx, types.AlertRecord{
			ID:        "breaker:" + ch,
			Condition: store.AlertBreaker,
			RepeatH:   repeatH,
			ObjectIDs: deferred[ch],
		}))
	}
	for _, a := range existing {
		if a.Active && a.Condition == store.AlertBreaker {
			ch := strings.TrimPrefix(a.ID, "breaker:")
			if len(deferred[ch]) == 0 {
				all = errors.Join(all, e.db.ClearAlert(ctx, a.ID))
			}
		}
	}
	return all
}

// Derive the outage from durable receipts so a restart cannot lose a hold
// or re-page the owner. Never include the question in an outage notification.
func (e *Engine) syncJudgeOutage(ctx context.Context) error {
	queue, err := e.db.WorkQueue(ctx)
	if err != nil {
		return err
	}
	for _, item := range queue {
		if item.Judged != nil && item.Judged.Outcome == types.OutcomeHold {
			return e.db.OpenAlert(ctx, types.AlertRecord{ID: store.AlertJudgeOutage, Condition: store.AlertJudgeOutage, ObjectIDs: []string{item.ID}})
		}
	}
	return e.db.ClearAlert(ctx, store.AlertJudgeOutage)
}

func (e *Engine) runAlerts(ctx context.Context) error {
	due, err := e.db.DueAlerts(ctx)
	if err != nil {
		return err
	}
	var all error
	for _, a := range due {
		if ctx.Err() != nil {
			return errors.Join(all, ctx.Err())
		}
		if a.Condition == store.AlertJudgeOutage {
			err := e.notify(ctx, AlertNotification{ID: a.ID + ":" + strings.Join(a.ObjectIDs, ""), Condition: a.Condition, Error: "Judge unavailable. Requests held for automatic retry."})
			if err == nil {
				err = e.markAlertSent(ctx, a.ID)
			}
			all = errors.Join(all, err)
			continue
		}
		if a.Condition == store.AlertBreaker {
			if len(a.ObjectIDs) == 0 {
				continue
			}
			ch := strings.TrimPrefix(a.ID, "breaker:")
			subjects := make([]string, 0, len(a.ObjectIDs))
			var sample types.Escalation
			var dailyLimit bool
			causes := map[string]int{}
			for _, escID := range a.ObjectIDs {
				if e.opts.Config.Channels[ch].IsDesk() {
					switch e.deferredBy[escID] {
					case "max_open":
						causes["Desk open-count reached max_open"]++
					case "max_per_24h":
						dailyLimit = true
						causes["24h delivery budget reached max_per_24h"]++
					default:
						causes["channel capacity"]++
					}
				}
				item, err := e.db.GetEscalation(ctx, escID)
				if err != nil {
					subjects = append(subjects, escID)
					continue
				}
				if sample.ID == "" {
					sample = item
				}
				if item.Envelope.Subject != nil && item.Envelope.Subject.Key != "" {
					subjects = append(subjects, item.Envelope.Subject.Key)
				} else {
					subjects = append(subjects, escID)
				}
			}
			alert := AlertNotification{
				ID:        a.ID,
				Condition: a.Condition,
				Packet:    sample,
				Error:     fmt.Sprintf("channel %s at capacity; waiting (%d): %s", ch, len(a.ObjectIDs), strings.Join(subjects, ", ")),
			}
			if len(causes) > 0 {
				var reasons []string
				for cause, n := range causes {
					reasons = append(reasons, fmt.Sprintf("%s (%d)", cause, n))
				}
				sort.Strings(reasons)
				if dailyLimit {
					ids, err := e.db.RecentSendIDs(ctx, ch, e.opts.Clock.Now().Add(-24*time.Hour))
					if err != nil {
						all = errors.Join(all, err)
					} else if len(ids) > 0 {
						reasons = append(reasons, "Local deliveries counted in 24h: "+strings.Join(ids, ", "))
					}
				}
				alert.Error = fmt.Sprintf("channel %s held anx ask before sending. %s. Waiting (%d): %s", ch, strings.Join(reasons, ", "), len(subjects), strings.Join(subjects, ", "))
			}
			if a.LastAlertAt != nil {
				alert.ID += ":" + a.LastAlertAt.Format(time.RFC3339Nano)
			}
			if err := e.notify(ctx, alert); err != nil {
				all = errors.Join(all, err)
				continue
			}
			if err := e.markAlertSent(ctx, a.ID); !errors.Is(err, store.ErrNotFound) {
				all = errors.Join(all, err)
			}
			continue
		}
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
		if err := e.markAlertSent(ctx, a.ID); !errors.Is(err, store.ErrNotFound) {
			all = errors.Join(all, err)
		}
	}
	return all
}
