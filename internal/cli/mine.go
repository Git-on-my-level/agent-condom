package cli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/store"
)

func (c *command) mine(ctx context.Context, args []string) (int, error) {
	flags := c.flags("mine")
	days := flags.Int("days", 30, "rolling intake window in days")
	project := flags.String("project", "", "project name")
	path := flags.String("db", "", "SQLite database path")
	format := c.format
	if err := c.parse(flags, args, 0, 0); err != nil {
		return 2, err
	}
	if *days < 0 {
		return 2, errors.New("--days must be non-negative")
	}
	var invalid error
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "project", "db":
			if strings.TrimSpace(f.Value.String()) == "" || strings.HasPrefix(f.Value.String(), "--") {
				invalid = fmt.Errorf("--%s needs a value", f.Name)
			}
		case "text", "json":
			if format != "" && format != f.Name {
				invalid = errors.New("--text and --json cannot be combined")
			}
			format = f.Name
		}
	})
	if invalid != nil {
		return 2, invalid
	}
	if *path == "" {
		node, err := config.LoadNode(c.NodePath)
		if err != nil {
			return 1, err
		}
		*path = filepath.Join(node.DataDir, "acdm.sqlite")
	}
	db, err := store.OpenReadOnly(ctx, *path)
	if err != nil {
		return 1, fmt.Errorf("open %s read-only: %w", *path, err)
	}
	defer db.Close()
	report, err := store.Mine(ctx, db, *days, *project)
	if err != nil {
		return 1, err
	}
	if c.format == "text" {
		return 0, writeMine(c.Out, report)
	}
	return 0, c.json(report)
}

// Keep user-supplied labels and judge errors on one printable table row.
func mineLabel(s string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, s)
}

func mineTime(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return t.UTC().Format(time.RFC3339)
}

func writeMine(out io.Writer, r store.MineReport) error {
	buf := bufio.NewWriter(out)
	w := tabwriter.NewWriter(buf, 0, 0, 2, ' ', 0)
	from := r.From
	if from == "" {
		from = "all time"
	}
	fmt.Fprintf(w, "Asks: %d  %s to %s", r.TotalEscalations, from, r.To)
	if r.Project != "" {
		fmt.Fprintf(w, "  project=%s", mineLabel(r.Project))
	}
	f := r.EscalationFunnel
	fmt.Fprint(w, "\n\nEscalation funnel (live)\nTotal\tResolved\tWithdrawn\tExpired\tUndeliverable\tElsewhere\tOpen\tResolution\n")
	fmt.Fprintf(w, "%d\t%d\t%d\t%d\t%d\t%d\t%d\t%.1f%%\n", f.Total, f.Resolved, f.Withdrawn, f.Expired,
		f.Undeliverable, f.AnsweredElsewhere, f.Open, f.ResolutionRatePct)
	l := r.JudgeLatency
	fmt.Fprintf(w, "\nJudge latency (s)  n=%d  p50=%.2f  p90=%.2f  p99=%.2f  max=%.2f  mean=%.2f\n",
		l.Count, l.P50Sec, l.P90Sec, l.P99Sec, l.MaxSec, l.MeanSec)
	fmt.Fprintf(w, "Human wait (s)  p50=%.2f  p90=%.2f    Withdrawal wait (s)  p50=%.2f\n",
		f.HumanLatencyP50Sec, f.HumanLatencyP90Sec, f.WithdrawLatencyP50Sec)
	if len(r.Weekly) > 0 {
		fmt.Fprint(w, "\nWeekly intake (UTC)\nWeek\tTotal\tAuto\tEscalate\tBounce\tChore\tResolved\tWithdrawn\tExpired\tUndeliverable\n")
		for _, b := range r.Weekly {
			fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\n", b.Week, b.Total, b.AutoAnswer,
				b.Escalate, b.Bounce, b.Chore, b.Resolved, b.Withdrawn, b.Expired, b.Undeliverable)
		}
	}
	if len(r.TopAskers) > 0 {
		fmt.Fprint(w, "\nTop askers\nAsker\tTotal\tBounced\tEscalated\tAuto\n")
		for _, a := range r.TopAskers {
			fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%d\n", mineLabel(a.AskerID), a.Total, a.Bounced, a.Escalated, a.AutoAnswered)
		}
	}
	if len(r.TopSubjects) > 0 {
		fmt.Fprint(w, "\nTop subjects\nSubject\tTotal\tBounced\tEscalated\tWithdrawn\n")
		for _, s := range r.TopSubjects {
			fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%d\n", mineLabel(s.SubjectKey), s.Total, s.Bounced, s.Escalated, s.Withdrawn)
		}
	}
	counts := func(title string, items []store.CountEntry) {
		if len(items) > 0 {
			fmt.Fprintf(w, "\nCount\t%s\n", title)
			for _, e := range items {
				fmt.Fprintf(w, "%d\t%s\n", e.Count, mineLabel(e.Key))
			}
		}
	}
	counts("Top guards", r.TopGuards)
	counts("Top judge errors", r.TopJudgeErrors)
	fmt.Fprintf(w, "\nPrecedents: %d citations, %d unique\n", r.TotalCitations, r.UniquePrecedents)
	counts("Top precedents", r.TopPrecedents)
	if len(r.DeliveryHealth) > 0 {
		fmt.Fprint(w, "\nDelivery health\nChannel\tStatus\tCount\tAvg attempts\tMax attempts\n")
		for _, h := range r.DeliveryHealth {
			fmt.Fprintf(w, "%s\t%s\t%d\t%.1f\t%d\n", mineLabel(h.Channel), mineLabel(string(h.Status)), h.Count, h.AvgAttempts, h.MaxAttempts)
		}
	}
	fmt.Fprintf(w, "\nStuck withdrawals: %d\n", len(r.StuckWithdrawals))
	if len(r.StuckWithdrawals) > 0 {
		fmt.Fprint(w, "Attempts\tNext retry\tChannel\tStatus\tDelivery\tEscalation\n")
		for _, d := range r.StuckWithdrawals {
			fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%s\n", d.Attempts, mineTime(d.NextRetryAt), mineLabel(d.Channel),
				mineLabel(string(d.Status)), mineLabel(d.DeliveryID), mineLabel(d.EscalationID))
		}
	}
	fmt.Fprintf(w, "\nOpen alerts (node-wide): %d\n", len(r.OpenAlerts))
	if len(r.OpenAlerts) > 0 {
		fmt.Fprint(w, "ID\tCondition\tLast alert\tObjects\n")
		for _, a := range r.OpenAlerts {
			fmt.Fprintf(w, "%s\t%s\t%s\t%d\n", mineLabel(a.ID), mineLabel(a.Condition), mineTime(a.LastAlertAt), a.ObjectCount)
		}
	}
	if err := w.Flush(); err != nil {
		return err
	}
	return buf.Flush()
}
