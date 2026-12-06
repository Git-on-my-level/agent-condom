package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const (
	inboxDefaultChannel = "inbox"
	inboxNotifyTimeout  = 10 * time.Second
	// InboxKindEscalation marks an item that awaits a human decision.
	InboxKindEscalation = "escalation"
	// InboxKindNotice marks an informational item with no resolve command.
	InboxKindNotice = "notice"
)

// InboxItem is the JSON document written to <dir>/<handle>.json.
type InboxItem struct {
	Handle         string   `json:"handle"`
	Channel        string   `json:"channel"`
	DeliveryID     string   `json:"delivery_id"`
	EscalationID   string   `json:"escalation_id"`
	DeliveredAt    string   `json:"delivered_at"`
	Kind           string   `json:"kind"`
	Topic          string   `json:"topic"`
	Question       string   `json:"question"`
	Recommendation string   `json:"recommendation"`
	Default        string   `json:"default"`
	Classes        []string `json:"classes"`
	Urgency        string   `json:"urgency"`
	SubjectURL     string   `json:"subject_url"`
	Packet         string   `json:"packet"`
	ResolveCommand string   `json:"resolve_command"`
}

// DeliveredTime parses DeliveredAt, returning the zero time when it is malformed.
func (i InboxItem) DeliveredTime() time.Time {
	t, _ := time.Parse(time.RFC3339, i.DeliveredAt)
	return t
}

// InboxDir returns the directory of a local inbox channel: options["dir"]
// (with ~ expanded) or <dataDir>/inbox/<channelName>.
func InboxDir(channelName string, cfg config.ChannelConfig, dataDir string) string {
	if dir := option(cfg.Options, "dir"); dir != "" {
		return expandTilde(dir)
	}
	return filepath.Join(dataDir, "inbox", channelName)
}

// WithChannelName returns cfg with the channel name recorded for inbox
// drivers. Other drivers are returned unchanged so their options stay exact.
func WithChannelName(cfg config.ChannelConfig, name string) config.ChannelConfig {
	if cfg.Driver != "inbox" {
		return cfg
	}
	cfg.Options = maps.Clone(cfg.Options)
	if cfg.Options == nil {
		cfg.Options = map[string]any{}
	}
	cfg.Options["_channel"] = name
	return cfg
}

func expandTilde(path string) string {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	return filepath.Join(home, strings.TrimPrefix(path, "~"))
}

// InboxDriver writes one JSON file per delivery into a local directory that
// the front-door agent reads with `acdm inbox`.
type InboxDriver struct {
	dir     string
	channel string
	clock   types.Clock
	notify  []string
	runner  CommandRunner
}

// NewInboxDriver validates the inbox options and returns the driver.
func NewInboxDriver(cfg config.ChannelConfig, deps Dependencies) (*InboxDriver, error) {
	notify, err := inboxNotify(cfg.Options)
	if err != nil {
		return nil, err
	}
	channel := option(cfg.Options, "_channel")
	if channel == "" {
		channel = inboxDefaultChannel
	}
	clock := deps.Clock
	if clock == nil {
		clock = types.RealClock{}
	}
	return &InboxDriver{
		dir:     InboxDir(channel, cfg, deps.StateDir),
		channel: channel,
		clock:   clock,
		notify:  notify,
		runner:  RunCommand,
	}, nil
}

func inboxNotify(options map[string]any) ([]string, error) {
	var items []string
	switch value := options["notify"].(type) {
	case nil:
		return nil, nil
	case []string:
		items = value
	case []any:
		for _, item := range value {
			s, ok := item.(string)
			if !ok {
				return nil, errors.New("inbox notify must be a list of strings")
			}
			items = append(items, s)
		}
	default:
		return nil, errors.New("inbox notify must be a list of strings")
	}
	if len(items) > 0 && items[0] == "" {
		return nil, errors.New("inbox notify needs a command")
	}
	return items, nil
}

// validInboxName rejects names that could escape the inbox directory.
func validInboxName(name string) bool {
	return name != "" && !strings.HasPrefix(name, ".") && !strings.ContainsAny(name, "/\\\x00")
}

func inboxPath(dir, handle string) string {
	return filepath.Join(dir, handle+".json")
}

// Deliver writes the item atomically. Re-delivery with an existing handle
// overwrites that file and does not run notify again.
func (d *InboxDriver) Deliver(ctx context.Context, req types.DeliverRequest) (types.DeliverResponse, error) {
	if !validInboxName(req.DeliveryID) {
		return types.DeliverResponse{}, fmt.Errorf("%w: invalid inbox delivery id", types.ErrPermanent)
	}
	handle := req.DeliveryID
	if req.ExistingHandle != "" {
		if !validInboxName(req.ExistingHandle) {
			return types.DeliverResponse{}, fmt.Errorf("%w: invalid inbox handle", types.ErrPermanent)
		}
		if _, err := os.Stat(inboxPath(d.dir, req.ExistingHandle)); err == nil {
			handle = req.ExistingHandle
		}
	}
	_, statErr := os.Stat(inboxPath(d.dir, handle))
	isNew := errors.Is(statErr, fs.ErrNotExist)
	if statErr != nil && !isNew {
		return types.DeliverResponse{}, fmt.Errorf("%w: stat inbox item: %w", types.ErrTransient, statErr)
	}

	packet, err := RenderPacket(req)
	if err != nil {
		return types.DeliverResponse{}, err
	}
	if notice := strings.TrimSpace(req.Notice); notice != "" {
		packet = notice + "\n\n" + packet
	}
	fields := packetFields(req)
	item := InboxItem{
		Handle:         handle,
		Channel:        d.channel,
		DeliveryID:     req.DeliveryID,
		EscalationID:   req.EscalationID,
		DeliveredAt:    d.clock.Now().UTC().Format(time.RFC3339),
		Kind:           InboxKindEscalation,
		Topic:          fields.Topic,
		Question:       req.Envelope.Question,
		Recommendation: fields.Recommendation,
		Default:        req.Envelope.Default,
		Classes:        append([]string{}, req.Judged.Classes...),
		Urgency:        string(req.Judged.Urgency),
		SubjectURL:     fields.SubjectURL,
		Packet:         packet,
		ResolveCommand: fields.ResolveCommand,
	}
	if req.Notification {
		item.Kind = InboxKindNotice
		item.ResolveCommand = ""
	}
	if err := writeInboxItem(d.dir, handle, item); err != nil {
		return types.DeliverResponse{}, fmt.Errorf("%w: write inbox item: %w", types.ErrTransient, err)
	}
	if isNew && len(d.notify) > 0 {
		d.runNotify(ctx, packet)
	}
	return types.DeliverResponse{Status: types.DeliveryDelivered, Handle: handle}, nil
}

func (d *InboxDriver) runNotify(ctx context.Context, packet string) {
	ctx, cancel := context.WithTimeout(ctx, inboxNotifyTimeout)
	defer cancel()
	if _, err := d.runner(ctx, d.notify, strings.NewReader(packet)); err != nil {
		log.Printf("acdm inbox channel %s: notify %s failed: %v", d.channel, d.notify[0], err)
	}
}

func writeInboxItem(dir, handle string, item InboxItem) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	body, err := json.MarshalIndent(item, "", "  ")
	if err != nil {
		return err
	}
	body = append(body, '\n')
	tmp, err := os.CreateTemp(dir, "."+handle+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, inboxPath(dir, handle)); err != nil {
		return err
	}
	committed = true
	return nil
}

// Find returns the handle when <delivery_id>.json exists, else nil.
func (d *InboxDriver) Find(_ context.Context, req types.FindRequest) (types.FindResponse, error) {
	if !validInboxName(req.DeliveryID) {
		return types.FindResponse{}, nil
	}
	_, err := os.Stat(inboxPath(d.dir, req.DeliveryID))
	switch {
	case err == nil:
		handle := req.DeliveryID
		return types.FindResponse{Handle: &handle}, nil
	case errors.Is(err, fs.ErrNotExist):
		return types.FindResponse{}, nil
	default:
		return types.FindResponse{}, fmt.Errorf("%w: stat inbox item: %w", types.ErrTransient, err)
	}
}

// Withdraw removes the item. A missing item is already withdrawn.
func (d *InboxDriver) Withdraw(_ context.Context, req types.WithdrawRequest) error {
	if !validInboxName(req.Handle) {
		return fmt.Errorf("%w: invalid inbox handle", types.ErrPermanent)
	}
	return RemoveInboxItem(d.dir, req.Handle)
}

// RemoveInboxItem deletes <dir>/<handle>.json; a missing file is not an error.
func RemoveInboxItem(dir, handle string) error {
	if !validInboxName(handle) {
		return fmt.Errorf("%w: invalid inbox handle", types.ErrPermanent)
	}
	err := os.Remove(inboxPath(dir, handle))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: remove inbox item: %w", types.ErrTransient, err)
	}
	return nil
}

// OpenCount counts escalation items; notices do not need a human decision.
func (d *InboxDriver) OpenCount(_ context.Context, _ types.OpenCountRequest) (types.OpenCountResponse, error) {
	items, err := ReadInboxItems(d.dir)
	if err != nil {
		return types.OpenCountResponse{}, fmt.Errorf("%w: read inbox: %w", types.ErrTransient, err)
	}
	open := 0
	for _, item := range items {
		if item.Kind == InboxKindEscalation {
			open++
		}
	}
	return types.OpenCountResponse{Open: open}, nil
}

// Poll returns no results: answers arrive through `acdm resolve`.
func (d *InboxDriver) Poll(_ context.Context, _ types.PollRequest) (types.PollResponse, error) {
	return types.PollResponse{Results: map[string]types.PollResult{}}, nil
}

// ReadInboxItems loads every <name>.json item in dir, oldest first. Malformed
// files are skipped. A missing directory is empty.
func ReadInboxItems(dir string) ([]InboxItem, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var items []InboxItem
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		var item InboxItem
		if json.Unmarshal(body, &item) != nil {
			continue
		}
		item.Handle = strings.TrimSuffix(name, ".json")
		if item.Classes == nil {
			item.Classes = []string{}
		}
		items = append(items, item)
	}
	slices.SortStableFunc(items, func(a, b InboxItem) int {
		return a.DeliveredTime().Compare(b.DeliveredTime())
	})
	return items, nil
}

var _ types.Driver = (*InboxDriver)(nil)
