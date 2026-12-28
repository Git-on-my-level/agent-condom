package cli

import (
	"context"
	"fmt"

	"github.com/Git-on-my-level/agent-condom/internal/update"
)

func (c *command) update(ctx context.Context, args []string) (int, error) {
	action, args, err := c.subcommand(args)
	if err != nil {
		return 2, err
	}
	flags := c.flags("update " + action)
	var check, scheduled bool
	count := 0
	switch action {
	case "status":
	case "now":
		flags.BoolVar(&check, "check", false, "")
		flags.BoolVar(&scheduled, "scheduled", false, "")
	case "policy":
		count = 1
	default:
		c.topic = "update"
		return 2, fmt.Errorf("unknown update action %q: use status, now or policy", action)
	}
	if err = c.parse(flags, args, count, count); err != nil {
		return 2, err
	}
	if check && scheduled {
		return 2, fmt.Errorf("--check cannot be combined with --scheduled")
	}
	m, err := update.New(c.Version)
	if err != nil {
		return 1, err
	}
	switch action {
	case "policy":
		p := flags.Arg(0)
		if !update.ValidPolicy(p) {
			return 2, fmt.Errorf("unknown update policy %q: use auto, notify or off", p)
		}
		if err = m.SetPolicy(p); err != nil {
			return 1, err
		}
		return 0, c.confirm(map[string]string{"policy": p}, "Saved update policy "+p)
	case "status":
		s, err := m.Status()
		if err != nil {
			return 1, err
		}
		return 0, c.json(s)
	default:
		var r update.Result
		if check {
			r, err = m.Check(ctx)
		} else {
			r, err = m.Now(ctx, scheduled)
		}
		if err != nil {
			return 1, err
		}
		return 0, c.json(r)
	}
}
