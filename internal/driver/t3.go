package driver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const defaultTitle = "[DECIDE] {{.Topic}} ({{.Key}})"

type t3PullRequest struct{ URL string }

type t3Thread struct {
	ID                string `json:"threadId"`
	Link              string
	Title             string
	Status            string
	Settled           bool
	SettledAt         *time.Time
	Archived          bool
	ArchivedAt        *time.Time
	LinkedPullRequest t3PullRequest
	PullRequests      []t3PullRequest
}

func (t t3Thread) open() bool {
	return t.ID != "" && !t.Settled && t.SettledAt == nil && !t.Archived &&
		t.ArchivedAt == nil && t.Status != "archived" && t.Status != "settled"
}

func (t t3Thread) owns(url string) bool {
	if url == "" {
		return false
	}
	if t.LinkedPullRequest.URL == url {
		return true
	}
	for _, pr := range t.PullRequests {
		if pr.URL == url {
			return true
		}
	}
	return false
}

type t3Detail struct {
	Messages []struct{ Role, Text string }
}

// SendLedger persists per-handle T3 send timestamps across daemon restarts.
type SendLedger interface {
	CountRecent(ctx context.Context, handle string, since time.Time) (int, error)
	RecordSend(ctx context.Context, handle string, at time.Time) error
}

type sendLedgerRow struct {
	Handle string    `json:"handle"`
	At     time.Time `json:"at"`
}

type fileSendLedger struct {
	path string
	mu   sync.Mutex
}

func newFileSendLedger(path string) *fileSendLedger {
	return &fileSendLedger{path: path}
}

func t3LedgerPath(options map[string]any, fallbackStateDir string) string {
	if p := option(options, "ledger_path"); p != "" {
		return p
	}
	dir := option(options, "state_dir")
	if dir == "" {
		dir = fallbackStateDir
	}
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "t3-sends.jsonl")
}

func (l *fileSendLedger) CountRecent(_ context.Context, handle string, since time.Time) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f, err := os.Open(l.path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	count := 0
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var row sendLedgerRow
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			continue
		}
		if row.Handle == handle && row.At.After(since) {
			count++
		}
	}
	return count, scanner.Err()
}

func (l *fileSendLedger) RecordSend(_ context.Context, handle string, at time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
		return err
	}
	body, err := json.Marshal(sendLedgerRow{Handle: handle, At: at.UTC()})
	if err != nil {
		return err
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(body, '\n')); err != nil {
		return errors.Join(err, f.Close())
	}
	return errors.Join(f.Sync(), f.Close())
}

// T3Driver delivers packets via the local T3 CLI. Its rolling send limit is
// persisted via SendLedger (or a file ledger when state_dir/ledger_path is configured).
type T3Driver struct {
	cmd     command
	clock   types.Clock
	options map[string]any
	ledger  SendLedger
	mu      sync.Mutex
	sends   map[string][]time.Time
}

func NewT3Driver(runner CommandRunner, clock types.Clock, timeout time.Duration) *T3Driver {
	if clock == nil {
		clock = types.RealClock{}
	}
	return &T3Driver{
		cmd: newCommand([]string{"t3", "thread"}, runner, timeout), clock: clock,
		sends: make(map[string][]time.Time),
	}
}

func (d *T3Driver) call(ctx context.Context, options map[string]any, stdin io.Reader, args []string, out any) error {
	verb := args[0]
	if base := option(options, "base_dir"); base != "" {
		args = append([]string{verb, "--base-dir", base}, args[1:]...)
	}
	body, err := d.cmd.run(ctx, stdin, args...)
	if err != nil {
		if errors.Is(err, types.ErrUncertain) && (verb == "list" || verb == "show") {
			return fmt.Errorf("%w: t3 thread %s timed out", types.ErrTransient, verb)
		}
		if errors.Is(err, types.ErrPermanent) || errors.Is(err, types.ErrUncertain) || errors.Is(err, types.ErrTransient) {
			return err
		}
		if errors.Is(err, exec.ErrNotFound) {
			return fmt.Errorf("%w: t3 thread %s could not run: %w", types.ErrPermanent, verb, err)
		}
		return fmt.Errorf("%w: t3 thread %s failed", types.ErrTransient, verb)
	}
	if out != nil && (json.Unmarshal(body, out) != nil || strings.TrimSpace(string(body)) == "null") {
		if verb == "start" || verb == "send" {
			return invalidResponse("deliver")
		}
		return invalidResponse(verb)
	}
	return nil
}

func t3Project(options map[string]any) string {
	if project := option(options, "project"); project != "" {
		return project
	}
	return "."
}

func (d *T3Driver) list(ctx context.Context, options map[string]any) ([]t3Thread, error) {
	var threads []t3Thread
	err := d.call(ctx, options, nil, []string{"list", "--json", "--project", t3Project(options)}, &threads)
	return threads, err
}

func selectThread(threads []t3Thread, data packetData) t3Thread {
	for _, handle := range []string{data.ExistingHandle, data.Envelope.PreferredHandle} {
		for _, thread := range threads {
			if handle != "" && thread.open() && (thread.ID == handle || thread.Link == handle) {
				return thread
			}
		}
	}
	for _, thread := range threads {
		if thread.open() && thread.owns(data.SubjectURL) {
			return thread
		}
	}
	for _, thread := range threads {
		if thread.open() && data.Key != "" && strings.Contains(thread.Title, "("+data.Key+")") {
			return thread
		}
	}
	return t3Thread{}
}

func (d *T3Driver) sleepFocusActive(ctx context.Context, options map[string]any) bool {
	gateCmd := option(options, "sleep_gate_cmd")
	if gateCmd == "" {
		return false
	}
	checkCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	body, err := d.cmd.runner(checkCtx, []string{gateCmd}, strings.NewReader(`{"tool_name":"AskUserQuestion"}`))
	if err != nil || len(body) == 0 {
		return false
	}
	var resp struct {
		HookSpecificOutput struct {
			PermissionDecision string `json:"permissionDecision"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return false
	}
	return strings.EqualFold(resp.HookSpecificOutput.PermissionDecision, "deny")
}

func (d *T3Driver) Deliver(ctx context.Context, req types.DeliverRequest) (types.DeliverResponse, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	req.Options = mergeOptions(d.options, req.Options)
	if !req.Notification && req.ExistingHandle == "" && d.sleepFocusActive(ctx, req.Options) {
		return types.DeliverResponse{}, fmt.Errorf("%w: sleep focus active", types.ErrPermanent)
	}
	packet, err := RenderPacket(req)
	if err != nil {
		return types.DeliverResponse{}, err
	}
	threads, err := d.list(ctx, req.Options)
	if err != nil {
		return types.DeliverResponse{}, err
	}
	data := packetFields(req)
	thread := selectThread(threads, data)
	if req.CheckDuplicate && !req.Notification {
		key := data.Key
		if key == "" {
			key = option(req.Options, "subject_key")
		}
		found, err := d.findMarker(ctx, req.Options, threads, req.DeliveryID, key, data.SubjectURL, thread.ID, false)
		if err != nil {
			return types.DeliverResponse{}, err
		}
		if found.ID != "" {
			return types.DeliverResponse{Status: types.DeliveryDelivered, Handle: found.ID, URL: found.Link}, nil
		}
	}
	now := d.clock.Now()
	cutoff := now.Add(-24 * time.Hour)
	ledger := d.activeLedger(req.Options)
	d.expireSends(cutoff)
	limit := sendLimit(req.Options)
	if thread.ID != "" {
		used, err := d.countRecent(ctx, ledger, thread.ID, cutoff)
		if err != nil {
			return types.DeliverResponse{}, fmt.Errorf("%w: read t3 send ledger: %v", types.ErrTransient, err)
		}
		if used >= limit {
			return types.DeliverResponse{Status: types.DeliveryDeferred}, nil
		}
		// Reserve the durable slot before invoking t3 send so an unwritable ledger
		// can never allow unrecorded sends past sends_per_handle_24h.
		if err := d.recordSend(ctx, ledger, thread.ID, now, false); err != nil {
			return types.DeliverResponse{}, fmt.Errorf("%w: write t3 send ledger: %v", types.ErrTransient, err)
		}
		var sent t3Thread
		err = d.call(ctx, req.Options, strings.NewReader(packet), []string{"send", "--json", "--", thread.ID, "-"}, &sent)
		if err != nil {
			return types.DeliverResponse{}, err
		}
		if sent.Link != "" {
			thread.Link = sent.Link
		}
	} else {
		titleTemplate := option(req.Options, "title_template")
		if titleTemplate == "" {
			titleTemplate = defaultTitle
		}
		title, err := render("title_template", titleTemplate, packetFields(req))
		if err != nil {
			return types.DeliverResponse{}, err
		}
		title = strings.Join(strings.Fields(title), " ")
		args := []string{"start", "--json", "--title=" + title}
		overrides, _ := req.Options["kind"].(map[string]any)
		kind, _ := overrides[req.Envelope.EffectiveKind()].(map[string]any)
		settings := mergeOptions(req.Options, kind)
		for _, key := range []string{"provider", "model"} {
			if value := option(settings, key); value != "" {
				args = append(args, "--"+key+"="+value)
			}
		}
		args = append(args, "--", t3Project(req.Options), "-")
		if err := d.call(ctx, req.Options, strings.NewReader(packet), args, &thread); err != nil {
			return types.DeliverResponse{}, err
		}
		if thread.ID == "" {
			return types.DeliverResponse{}, invalidResponse("deliver")
		}
		if err := d.recordSend(ctx, ledger, thread.ID, now, true); err != nil {
			// The thread was already started; surface the ledger write failure as uncertain
			// while retaining the in-memory send slot so the 24h cap still holds.
			return types.DeliverResponse{}, fmt.Errorf("%w: write t3 send ledger after start: %v", types.ErrUncertain, err)
		}
	}
	return types.DeliverResponse{Status: types.DeliveryDelivered, Handle: thread.ID, URL: thread.Link}, nil
}

func (d *T3Driver) activeLedger(options map[string]any) SendLedger {
	if d.ledger != nil {
		return d.ledger
	}
	if path := t3LedgerPath(options, ""); path != "" {
		d.ledger = newFileSendLedger(path)
		return d.ledger
	}
	return nil
}

func (d *T3Driver) countRecent(ctx context.Context, ledger SendLedger, handle string, cutoff time.Time) (int, error) {
	mem := len(d.sends[handle])
	if ledger == nil {
		return mem, nil
	}
	persisted, err := ledger.CountRecent(ctx, handle, cutoff)
	if err != nil {
		return 0, err
	}
	if mem > persisted {
		return mem, nil
	}
	return persisted, nil
}

func (d *T3Driver) recordSend(ctx context.Context, ledger SendLedger, handle string, now time.Time, alreadySent bool) error {
	if alreadySent {
		d.sends[handle] = append(d.sends[handle], now)
	}
	if ledger != nil {
		if err := ledger.RecordSend(ctx, handle, now); err != nil {
			return err
		}
	}
	if !alreadySent {
		d.sends[handle] = append(d.sends[handle], now)
	}
	return nil
}

func sendLimit(options map[string]any) int {
	if n, err := strconv.Atoi(fmt.Sprint(options["sends_per_handle_24h"])); err == nil && n > 0 {
		return n
	}
	return 20
}

func (d *T3Driver) expireSends(cutoff time.Time) {
	for id, sent := range d.sends {
		first := 0
		for first < len(sent) && !sent[first].After(cutoff) {
			first++
		}
		if first == len(sent) {
			delete(d.sends, id)
		} else {
			d.sends[id] = sent[first:]
		}
	}
}

func (d *T3Driver) OpenCount(ctx context.Context, req types.OpenCountRequest) (types.OpenCountResponse, error) {
	options := mergeOptions(d.options, req.Options)
	threads, err := d.list(ctx, options)
	prefix := option(options, "title_prefix")
	if prefix == "" {
		prefix = "[DECIDE]"
	}
	var out types.OpenCountResponse
	for _, thread := range threads {
		if thread.open() && strings.HasPrefix(thread.Title, prefix) {
			out.Open++
		}
	}
	return out, err
}

func (d *T3Driver) Find(ctx context.Context, req types.FindRequest) (types.FindResponse, error) {
	options := mergeOptions(d.options, req.Options)
	threads, err := d.list(ctx, options)
	if err != nil {
		return types.FindResponse{}, err
	}
	found, err := d.findMarker(ctx, options, threads, req.DeliveryID, option(options, "subject_key"), option(options, "subject_url"), "", true)
	if err != nil || found.ID == "" {
		return types.FindResponse{}, err
	}
	return types.FindResponse{Handle: &found.ID}, nil
}

func (d *T3Driver) scanThread(ctx context.Context, options map[string]any, id, deliveryID string) (found, provenAbsent bool, err error) {
	const window = 100
	var detail t3Detail
	if err := d.call(ctx, options, nil, []string{"show", "--json", "--messages", strconv.Itoa(window), "--", id}, &detail); err != nil {
		return false, false, err
	}
	for _, message := range detail.Messages {
		if message.Role == "user" && hasMarker(message.Text, deliveryID) {
			return true, false, nil
		}
	}
	return false, len(detail.Messages) < window, nil
}

// Find also searches unrelated threads for a positive match. Only a truncated
// candidate window prevents delivery, and a later exact match takes priority.
func (d *T3Driver) findMarker(ctx context.Context, options map[string]any, threads []t3Thread, deliveryID, key, url, selected string, searchAll bool) (t3Thread, error) {
	unproven := false
	for _, prioritized := range []bool{true, false} {
		if !prioritized && !searchAll {
			break
		}
		for _, thread := range threads {
			candidate := thread.ID == selected || thread.owns(url) || key != "" && strings.Contains(thread.Title, "("+key+")")
			if thread.ID == "" || candidate != prioritized {
				continue
			}
			found, absent, err := d.scanThread(ctx, options, thread.ID, deliveryID)
			if err != nil {
				return t3Thread{}, err
			}
			if found {
				return thread, nil
			}
			if candidate && !absent {
				unproven = true
			}
		}
	}
	if unproven {
		return t3Thread{}, fmt.Errorf("%w: t3 show window did not prove absence of %s", types.ErrUncertain, deliveryID)
	}
	return t3Thread{}, nil
}

func (d *T3Driver) Withdraw(ctx context.Context, req types.WithdrawRequest) error {
	options := mergeOptions(d.options, req.Options)
	message := "This decision request was withdrawn."
	if reason := strings.TrimSpace(req.Reason); reason != "" {
		message += " " + reason
	}
	return d.call(ctx, options, strings.NewReader(message), []string{"send", "--json", "--", req.Handle, "-"}, nil)
}

func (d *T3Driver) Poll(ctx context.Context, req types.PollRequest) (types.PollResponse, error) {
	out := types.PollResponse{Results: make(map[string]types.PollResult)}
	if len(req.Handles) == 0 {
		return out, nil
	}
	threads, err := d.list(ctx, mergeOptions(d.options, req.Options))
	if err != nil {
		return types.PollResponse{}, err
	}
	open := make(map[string]bool)
	for _, thread := range threads {
		open[thread.ID] = thread.open()
	}
	for _, handle := range req.Handles {
		state := types.PollDismissed
		if open[handle] {
			state = types.PollOpen
		}
		out.Results[handle] = types.PollResult{State: state}
	}
	return out, nil
}

var _ types.Driver = (*T3Driver)(nil)
