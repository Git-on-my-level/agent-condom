package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/api"
	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/driver"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const (
	inboxNoticeRetention = 7 * 24 * time.Hour
	inboxUnreachable     = "acdm node unreachable; showing items without pruning"
)

// inboxEntry pairs a loaded item with its directory so pruning can remove it.
type inboxEntry struct {
	dir  string
	item driver.InboxItem
}

// inbox lists open items in local inbox channels. Escalation files whose
// escalation the node reports closed are deleted.
func (c *command) inbox(ctx context.Context, args []string) (int, error) {
	flags := c.nodeFlags("inbox")
	var asHook, all bool
	flags.BoolVar(&asHook, "hook", false, "print nothing when empty; otherwise a compact block for hooks")
	flags.BoolVar(&all, "all", false, "include notices")
	if err := c.parse(flags, args, 0, 0); err != nil {
		return 2, err
	}
	node, cfg, err := c.configs()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			err = failure{error: fmt.Errorf("inbox items are files on the node's host, and this host has no node config: %w", err)}
		}
		return 1, err
	}
	entries, err := c.loadInbox(node, cfg)
	if err != nil {
		return 1, err
	}
	kept := c.pruneInbox(ctx, entries, all)
	switch {
	case asHook:
		writeInboxHook(c.Out, kept)
	case c.format == "text":
		writeInboxHuman(c.Out, kept, time.Now())
	default:
		items := make([]driver.InboxItem, 0, len(kept))
		for _, entry := range kept {
			items = append(items, entry.item)
		}
		return 0, c.json(items)
	}
	return 0, nil
}

// loadInbox reads every local inbox channel directory once, oldest item first.
func (c *command) loadInbox(node *config.NodeConfig, cfg *config.Config) ([]inboxEntry, error) {
	var entries []inboxEntry
	seen := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(cfg.Channels)) {
		ch := cfg.Channels[name]
		if ch.Driver != "inbox" || (ch.Home != "*" && ch.Home != node.Name) {
			continue
		}
		dir := driver.InboxDir(name, ch, node.DataDir)
		if seen[dir] {
			continue
		}
		seen[dir] = true
		items, err := driver.ReadInboxItems(dir)
		if err != nil {
			return nil, fmt.Errorf("channel %s: read inbox: %w", name, err)
		}
		for _, item := range items {
			entries = append(entries, inboxEntry{dir: dir, item: item})
		}
	}
	slices.SortStableFunc(entries, func(a, b inboxEntry) int {
		return a.item.DeliveredTime().Compare(b.item.DeliveredTime())
	})
	return entries, nil
}

// pruneInbox deletes escalation items the node reports closed and notices
// older than the retention window, and returns the items to show. Without a
// reachable node every escalation is kept.
func (c *command) pruneInbox(ctx context.Context, entries []inboxEntry, all bool) []inboxEntry {
	client, err := c.client()
	reachable := err == nil
	warned := false
	warn := func() {
		if !warned {
			c.warn(inboxUnreachable)
			warned = true
		}
	}
	if !reachable {
		warn()
	}
	now := time.Now()
	var kept []inboxEntry
	for _, entry := range entries {
		if entry.item.Kind == driver.InboxKindNotice {
			delivered := entry.item.DeliveredTime()
			if reachable && !delivered.IsZero() && now.Sub(delivered) > inboxNoticeRetention {
				c.removeInbox(entry)
				continue
			}
			if all {
				kept = append(kept, entry)
			}
			continue
		}
		if reachable {
			esc, err := client.Get(ctx, entry.item.EscalationID, 0)
			switch {
			case errors.Is(err, api.ErrUnreachable):
				reachable = false
				warn()
			case err == nil && esc.State == types.StateClosed:
				c.removeInbox(entry)
				continue
			}
		}
		kept = append(kept, entry)
	}
	return kept
}

func (c *command) removeInbox(entry inboxEntry) {
	if err := driver.RemoveInboxItem(entry.dir, entry.item.Handle); err != nil {
		c.warn(fmt.Sprintf("could not remove %s: %v", entry.item.Handle, err))
	}
}

func writeInboxHuman(w io.Writer, entries []inboxEntry, now time.Time) {
	if len(entries) == 0 {
		fmt.Fprintln(w, "No open escalations.")
		return
	}
	for _, entry := range entries {
		item := entry.item
		header := fmt.Sprintf("## %s  (%s ago, %s", item.EscalationID, inboxAge(now, item), item.Urgency)
		if len(item.Classes) > 0 {
			header += ", classes: " + strings.Join(item.Classes, ", ")
		}
		fmt.Fprintln(w, header+")")
		fmt.Fprintln(w, strings.TrimSpace(item.Packet))
		if item.ResolveCommand != "" {
			// Rendered packets usually carry the command already; print it
			// once, with the flags the front door adds.
			if !strings.Contains(item.Packet, item.ResolveCommand) {
				fmt.Fprintf(w, "\nResolve: %s\n", item.ResolveCommand)
			}
			fmt.Fprintln(w, "Answer by adding --choice \"<choice>\" or --text \"<text>\", plus --by NAME and optionally --remember \"rule\".")
		}
		fmt.Fprintln(w)
	}
}

// writeInboxHook prints only escalations; notices never need a decision.
// Hook output lands in every session that runs the hook, including asker
// sessions, so it never includes answer tokens or resolve commands.
func writeInboxHook(w io.Writer, entries []inboxEntry) {
	var lines []string
	for _, entry := range entries {
		item := entry.item
		if item.Kind != driver.InboxKindEscalation {
			continue
		}
		topic := strings.Join(strings.Fields(item.Topic), " ")
		if topic == "" {
			topic = item.EscalationID
		}
		lines = append(lines, fmt.Sprintf("- %s (%s, %s)", topic, item.EscalationID, item.Urgency))
	}
	if len(lines) == 0 {
		return
	}
	fmt.Fprintf(w, "acdm: %d open escalation(s) need your human's decision.\n", len(lines))
	for _, line := range lines {
		fmt.Fprintln(w, line)
	}
	fmt.Fprintln(w, "If you are your human's front-door agent, run `acdm inbox` for each packet and its resolve command, present them, and resolve with the human's answer. Otherwise ignore this; never resolve your own asks.")
}

func inboxAge(now time.Time, item driver.InboxItem) string {
	delivered := item.DeliveredTime()
	if delivered.IsZero() {
		return "unknown"
	}
	d := now.Sub(delivered)
	switch {
	case d < 0:
		return "0s"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}
