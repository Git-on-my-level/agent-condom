package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/api"
	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/driver"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func (c *command) rule(ctx context.Context, args []string) (int, error) {
	action, args, err := c.subcommand(args)
	if err != nil {
		return 2, err
	}
	if _, ok := leafHelp["rule "+action]; !ok {
		return 2, fmt.Errorf("unknown rule action %q: use add, list or expire", action)
	}
	flags := c.nodeFlags("rule " + action)
	if len(args) == 0 && action != "list" {
		return 0, flag.ErrHelp
	}
	switch action {
	case "add":
		var req api.AddRuleRequest
		flags.StringVar(&req.Project, "project", "default", "precedent project")
		flags.StringVar(&req.RuleText, "text", "", "precedent text")
		flags.StringVar(&req.Question, "question", "", "exact question answered (optional)")
		flags.StringVar(&req.Words, "words", "", "exact verbatim human words (optional)")
		flags.StringVar(&req.Status, "status", "", "precedent status (default in_force, or conditional)")
		flags.StringVar(&req.Condition, "condition", "", "condition under which a conditional precedent binds")
		flags.StringVar(&req.CreatedBy, "by", "", "precedent author")
		flags.BoolVar(&req.AllowOneTime, "allow-one-time", false, "override one-time approval refusal when the rule really is standing")
		classes := flags.String("classes", "", "comma-separated class names")
		expires := flags.String("expires", "", "expiration date (YYYY-MM-DD, UTC)")
		if err := c.parse(flags, args, 0, 0); err != nil {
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
		if err := c.parse(flags, args, 0, 0); err != nil {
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
	default:
		if err := c.parse(flags, args, 1, 1); err != nil {
			return 2, err
		}
		client, err := c.client()
		if err != nil {
			return 0, err
		}
		id := flags.Arg(0)
		if err := client.ExpireRule(ctx, id); err != nil {
			return 0, err
		}
		return 0, c.confirm(map[string]string{"status": "expired", "id": id}, id+" expired")
	}
}

func (c *command) report(ctx context.Context, args []string) (int, error) {
	flags := c.nodeFlags("report")
	date := flags.String("date", time.Now().UTC().Format(time.DateOnly), "UTC report date")
	limit := flags.Int("limit", 20, "auto-answers to list")
	all := flags.Bool("all", false, "list every auto-answer in full")
	if err := c.parse(flags, args, 0, 0); err != nil {
		return 2, err
	}
	if *limit < 0 {
		return 2, errors.New("--limit must not be negative")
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
	if *all {
		*limit = len(report.AutoAnswers)
	}
	summary := summarizeReport(report, *limit)
	if c.format != "text" {
		if *all {
			return 0, c.json(report)
		}
		return 0, c.json(summary)
	}
	fmt.Fprintf(c.Out, "%s  shadow_judged=%d\n", report.Date, report.ShadowJudged)
	fmt.Fprintln(c.Out, "Intake by mode")
	writeCounts(c, report.IntakeByMode)
	fmt.Fprintln(c.Out, "Outcomes")
	writeCounts(c, report.Outcomes)
	for _, item := range summary.AutoAnswers {
		fmt.Fprintf(c.Out, "%s  %s\n", item.ID, item.Text)
	}
	if summary.Next != "" {
		fmt.Fprintf(c.Out, "Showing %d of %d auto-answers; run %s\n", len(summary.AutoAnswers), summary.AutoAnswersTotal, summary.Next+" --text")
	}
	return 0, nil
}

type reportSummary struct {
	Date             string                    `json:"date"`
	IntakeByMode     map[string]int            `json:"intake_by_mode,omitempty"`
	Outcomes         map[types.ClosedState]int `json:"outcomes,omitempty"`
	Withdrawals      map[string]string         `json:"withdrawals,omitempty"`
	ShadowJudged     int                       `json:"shadow_judged"`
	AutoAnswersTotal int                       `json:"auto_answers_total"`
	AutoAnswers      []autoAnswer              `json:"auto_answers"`
	Next             string                    `json:"next,omitempty"`
}

type autoAnswer struct {
	ID   string `json:"id"`
	Text string `json:"text,omitempty"`
}

// summarizeReport lists the newest auto-answers by ID and text.
func summarizeReport(report api.Report, limit int) reportSummary {
	summary := reportSummary{
		Date: report.Date, IntakeByMode: report.IntakeByMode, Outcomes: report.Outcomes,
		Withdrawals: report.Withdrawals, ShadowJudged: report.ShadowJudged,
		AutoAnswersTotal: len(report.AutoAnswers), AutoAnswers: []autoAnswer{},
	}
	items := slices.Clone(report.AutoAnswers)
	slices.SortStableFunc(items, func(a, b types.Escalation) int { return b.CreatedAt.Compare(a.CreatedAt) })
	if len(items) > limit {
		items = items[:limit]
		summary.Next = "acdm report --date " + report.Date + " --all"
	}
	for _, item := range items {
		row := autoAnswer{ID: item.ID}
		if item.Closed != nil {
			row.Text = item.Closed.Text
		}
		summary.AutoAnswers = append(summary.AutoAnswers, row)
	}
	return summary
}

func (c *command) status(ctx context.Context, args []string) (int, error) {
	flags := c.nodeFlags("status")
	fleet := flags.Bool("fleet", false, "include peer health and queue stock")
	if err := c.parse(flags, args, 0, 0); err != nil {
		return 2, err
	}
	if *fleet {
		if c.url != "" {
			return 2, errors.New("--fleet uses the local config and cannot be combined with --url")
		}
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
		if c.format != "text" {
			if results == nil {
				results = []FleetNode{}
			}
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
	if c.format != "text" {
		return 0, c.json(result)
	}
	fmt.Fprintln(c.Out, result.Node)
	c.writeStatus(result)
	return 0, nil
}

func writeCounts[K ~string](c *command, counts map[K]int) {
	keys := make([]K, 0, len(counts))
	for key := range counts {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		fmt.Fprintf(c.Out, "  %s  %d\n", key, counts[key])
	}
}

func (c *command) writeStatus(status types.PeerStatus) {
	fmt.Fprintf(c.Out, "  oldest_open_age_sec=%d  dead_callbacks=%d  breaker_active=%t\n",
		status.OldestOpenAgeSec, status.DeadCallbacks, status.BreakerActive)
	writeCounts(c, status.Stock)
}

func (c *command) nodeCommand(ctx context.Context, name string, args []string) (int, error) {
	flags := c.flags(name)
	var all bool
	if name == "doctor" {
		flags.BoolVar(&all, "all", false, "include passing checks")
	}
	if err := c.parse(flags, args, 0, 0); err != nil {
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
	return c.doctor(checks, all)
}

type checkRow struct {
	Status string `json:"status"`
	Name   string `json:"name"`
	Detail string `json:"detail,omitempty"`
}

// doctor prints counts and the checks that need attention; text lists all.
func (c *command) doctor(checks []Check, all bool) (int, error) {
	result := struct {
		OK     bool           `json:"ok"`
		Counts map[string]int `json:"counts"`
		Checks []checkRow     `json:"checks"`
	}{Counts: map[string]int{"ok": 0, "warn": 0, "failed": 0}, Checks: []checkRow{}}
	for _, check := range checks {
		status := "ok"
		switch {
		case check.Warn:
			status = "warn"
		case !check.OK:
			status = "failed"
		}
		result.Counts[status]++
		if c.format == "text" {
			fmt.Fprintf(c.Out, "%s  %s  %s\n", status, check.Name, check.Detail)
		} else if all || status != "ok" {
			result.Checks = append(result.Checks, checkRow{status, check.Name, check.Detail})
		}
	}
	result.OK = result.Counts["failed"] == 0
	code := 0
	if !result.OK {
		code = 1
	}
	if c.format == "text" {
		return code, nil
	}
	return code, c.json(result)
}

func executableChecks(cfg *config.Config, localNode string) []Check {
	checks := []Check{{Name: "config", Detail: "validated local route fallback", OK: true}}
	check := func(name string, argv []string) {
		if len(argv) == 0 || argv[0] == "" {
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
		case "anx_desk", "anx":
			_, err := driver.NewDriver(channel, driver.Dependencies{})
			detail := "Desk HTTP configuration"
			if err != nil {
				detail = err.Error()
			}
			checks = append(checks, Check{Name: "channel." + name, Detail: detail, OK: err == nil})
		case "t3":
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
		if len(project.OnPrecedentCmd) > 0 {
			check("project."+name+".on_precedent_cmd", project.OnPrecedentCmd)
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
