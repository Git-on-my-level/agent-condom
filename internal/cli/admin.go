package cli

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/api"
	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func (c command) rule(ctx context.Context, args []string) (int, error) {
	const syntax = "rule add|list|expire"
	if len(args) == 0 {
		return 2, fmt.Errorf("usage: acdm %s", syntax)
	}
	flags := c.flags("rule " + args[0])
	switch args[0] {
	case "add":
		var req api.AddRuleRequest
		flags.StringVar(&req.Project, "project", "default", "precedent project")
		flags.StringVar(&req.RuleText, "text", "", "precedent text")
		flags.StringVar(&req.CreatedBy, "by", "", "precedent author")
		classes := flags.String("classes", "", "comma-separated class names")
		expires := flags.String("expires", "", "expiration date (YYYY-MM-DD, UTC)")
		if err := parse(flags, args[1:], 0, 0, "rule add --text TEXT [--project PROJECT] [--classes CLASSES]"); err != nil {
			return 2, err
		}
		if strings.TrimSpace(req.RuleText) == "" || strings.TrimSpace(req.Project) == "" {
			return 2, errors.New("rule add requires a project and --text")
		}
		for _, class := range strings.Split(*classes, ",") {
			if name := strings.TrimSpace(class); name != "" {
				req.Classes = append(req.Classes, name)
			}
		}
		if *expires != "" {
			date, err := time.Parse(time.DateOnly, *expires)
			if err != nil {
				return 2, errors.New("--expires must be YYYY-MM-DD")
			}
			req.ExpiresAt = &date
		}
		client, err := c.client()
		if err != nil {
			return 0, err
		}
		result, err := client.AddRule(ctx, req)
		if err != nil {
			return 0, err
		}
		return 0, c.json(result)
	case "list":
		if err := parse(flags, args[1:], 0, 0, "rule list"); err != nil {
			return 2, err
		}
		client, err := c.client()
		if err != nil {
			return 0, err
		}
		result, err := client.ListRules(ctx)
		if err != nil {
			return 0, err
		}
		return 0, c.json(result)
	case "expire":
		if err := parse(flags, args[1:], 1, 1, "rule expire ID"); err != nil {
			return 2, err
		}
		client, err := c.client()
		if err != nil {
			return 0, err
		}
		return 0, client.ExpireRule(ctx, flags.Arg(0))
	default:
		return 2, fmt.Errorf("usage: acdm %s", syntax)
	}
}

func (c command) report(ctx context.Context, args []string) (int, error) {
	flags := c.flags("report")
	date := flags.String("date", time.Now().UTC().Format(time.DateOnly), "UTC report date")
	asJSON := flags.Bool("json", false, "write JSON")
	if err := parse(flags, args, 0, 0, "report [--date YYYY-MM-DD] [--json]"); err != nil {
		return 2, err
	}
	if _, err := time.Parse(time.DateOnly, *date); err != nil {
		return 2, errors.New("--date must be YYYY-MM-DD")
	}
	client, err := c.client()
	if err != nil {
		return 0, err
	}
	report, err := client.Report(ctx, *date)
	if err != nil {
		return 0, err
	}
	if *asJSON {
		return 0, c.json(report)
	}
	fmt.Fprintf(c.Out, "%s  shadow_judged=%d\n", report.Date, report.ShadowJudged)
	fmt.Fprintf(c.Out, "Third-person human_action drafts guarded  %d on report date, %d over 7 days\n",
		report.ThirdPersonHumanActionGuarded, report.ThirdPersonHumanActionGuarded7d)
	fmt.Fprintln(c.Out, "Intake by mode")
	writeCounts(c, report.IntakeByMode)
	fmt.Fprintln(c.Out, "Outcomes")
	writeCounts(c, report.Outcomes)
	for _, item := range report.AutoAnswers {
		if item.Closed != nil {
			fmt.Fprintf(c.Out, "%s  %s\n", item.ID, item.Closed.Text)
		}
	}
	return 0, nil
}

func (c command) status(ctx context.Context, args []string) (int, error) {
	flags := c.flags("status")
	fleet := flags.Bool("fleet", false, "include peer health and queue stock")
	asJSON := flags.Bool("json", false, "write JSON")
	if err := parse(flags, args, 0, 0, "status [--fleet] [--json]"); err != nil {
		return 2, err
	}
	if *fleet {
		if c.Runtime == nil {
			return 0, errors.New("fleet status backend is unavailable")
		}
		node, cfg, err := c.configs()
		if err != nil {
			return 0, err
		}
		results, err := c.Runtime.FleetStatus(ctx, node, cfg)
		if err != nil {
			return 0, err
		}
		if *asJSON {
			return 0, c.json(results)
		}
		for _, result := range results {
			name := result.Status.Node
			if result.Health != nil && name == "" {
				name = result.Health.Node
			}
			fmt.Fprintf(c.Out, "%s  config_skew=%t", name, result.ConfigSkew)
			if result.Health != nil {
				fmt.Fprintf(c.Out, "  healthy=%t", result.Health.OK)
			}
			fmt.Fprintln(c.Out)
			if result.Error != "" {
				fmt.Fprintln(c.Out, result.Error)
			} else {
				c.writeStatus(result.Status)
			}
		}
		return 0, nil
	}
	client, err := c.client()
	if err != nil {
		return 0, err
	}
	result, err := client.Status(ctx)
	if err != nil {
		return 0, err
	}
	if *asJSON {
		return 0, c.json(result)
	}
	fmt.Fprintln(c.Out, result.Node)
	c.writeStatus(result)
	return 0, nil
}

func writeCounts[K ~string](c command, counts map[K]int) {
	keys := make([]K, 0, len(counts))
	for key := range counts {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		fmt.Fprintf(c.Out, "  %s  %d\n", key, counts[key])
	}
}

func (c command) writeStatus(status types.PeerStatus) {
	fmt.Fprintf(c.Out, "  oldest_open_age_sec=%d  dead_callbacks=%d  breaker_active=%t\n",
		status.OldestOpenAgeSec, status.DeadCallbacks, status.BreakerActive)
	writeCounts(c, status.Stock)
}

func (c command) nodeCommand(ctx context.Context, name string, args []string) (int, error) {
	flags := c.flags(name)
	if err := parse(flags, args, 0, 0, name); err != nil {
		return 2, err
	}
	node, cfg, err := c.configs()
	if err != nil {
		return 0, err
	}
	if name == "serve" {
		if c.Runtime == nil {
			return 0, errors.New("daemon backend is unavailable")
		}
		return 0, c.Runtime.Serve(ctx, node, cfg)
	}
	checks := executableChecks(cfg, node.Name)
	if _, err := api.NewClient(node.ListenLocal); err != nil {
		checks = append(checks, Check{Name: "listen_local", Detail: err.Error()})
	}
	if c.Runtime != nil {
		extra, err := c.Runtime.Doctor(ctx, node, cfg)
		if err != nil {
			return 0, err
		}
		checks = append(checks, extra...)
	}
	failed := false
	for _, check := range checks {
		status := "ok"
		switch {
		case check.Warn:
			status = "warn"
		case !check.OK:
			status = "failed"
			failed = true
		}
		fmt.Fprintf(c.Out, "%s  %s  %s\n", status, check.Name, check.Detail)
	}
	if failed {
		return 1, nil
	}
	return 0, nil
}

func executableChecks(cfg *config.Config, localNode string) []Check {
	checks := []Check{{Name: "config", Detail: "validated local route fallback", OK: true}}
	check := func(name string, argv []string) {
		if len(argv) == 0 {
			checks = append(checks, Check{Name: name, Detail: "executable is required"})
			return
		}
		_, err := exec.LookPath(argv[0])
		if err != nil {
			checks = append(checks, Check{Name: name, Detail: err.Error()})
		} else {
			checks = append(checks, Check{Name: name, Detail: argv[0], OK: true})
		}
	}
	for i, runner := range cfg.Judge.Chain {
		check(fmt.Sprintf("judge.chain[%d]", i), runner.Argv)
	}
	for name, channel := range cfg.Channels {
		if channel.Home != "*" && channel.Home != localNode {
			continue
		}
		switch channel.Driver {
		case "exec":
			check("channel."+name, channel.Argv)
		case "t3", "anx":
			check("channel."+name, []string{channel.Driver})
		}
	}
	for name, callback := range cfg.Callbacks {
		check("callback."+name, callback.Argv)
	}
	for name, project := range cfg.Projects {
		if len(project.PrecedentsCmd) > 0 {
			check("project."+name+".precedents_cmd", project.PrecedentsCmd)
		}
		if project.Judge != nil {
			for i, runner := range project.Judge.Chain {
				check(fmt.Sprintf("project.%s.judge.chain[%d]", name, i), runner.Argv)
			}
		}
	}
	slices.SortFunc(checks, func(a, b Check) int { return strings.Compare(a.Name, b.Name) })
	return checks
}
