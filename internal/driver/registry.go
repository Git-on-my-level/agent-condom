package driver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

// Dependencies supply process execution, durable send accounting, and time to built-in drivers.
type Dependencies struct {
	Runner     CommandRunner
	Clock      types.Clock
	StateDir   string
	SendLedger SendLedger
}

func NewDriver(cfg config.ChannelConfig, deps Dependencies) (types.Driver, error) {
	var timeout time.Duration
	if cfg.AckTimeout != "" {
		var err error
		timeout, err = time.ParseDuration(cfg.AckTimeout)
		if err != nil || timeout <= 0 {
			return nil, fmt.Errorf("ack_timeout must be a positive duration")
		}
	}
	switch cfg.Driver {
	case "exec":
		d, err := NewExecDriver(cfg.Argv, timeout)
		if err != nil {
			return nil, err
		}
		d.options = maps.Clone(cfg.Options)
		return d, nil
	case "t3":
		d := NewT3Driver(deps.Runner, deps.Clock, timeout)
		d.options = maps.Clone(cfg.Options)
		if deps.SendLedger != nil {
			d.ledger = deps.SendLedger
		} else if path := t3LedgerPath(d.options, deps.StateDir); path != "" {
			d.ledger = newFileSendLedger(path)
		}
		return d, nil
	case "anx":
		d := NewANXDriver(deps.Runner, timeout)
		d.options = maps.Clone(cfg.Options)
		return d, nil
	case "inbox":
		d, err := NewInboxDriver(cfg, deps)
		if err != nil {
			return nil, err
		}
		return d, nil
	default:
		return nil, fmt.Errorf("unknown channel driver %q", cfg.Driver)
	}
}

func mergeOptions(defaults, overrides map[string]any) map[string]any {
	merged := make(map[string]any, len(defaults)+len(overrides))
	maps.Copy(merged, defaults)
	maps.Copy(merged, overrides)
	return merged
}

func option(options map[string]any, key string) string {
	value, _ := options[key].(string)
	return value
}

func jsonInput(value any) (*bytes.Reader, error) {
	body, err := json.Marshal(value)
	return bytes.NewReader(body), err
}
