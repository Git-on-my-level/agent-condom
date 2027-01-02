package driver

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const pngHeader = "\x89PNG\r\n\x1a\n"

type richDesk struct {
	mu      sync.Mutex
	uploads []string // Content types.
	keys    []string
	asks    []map[string]any
	status  int    // Upload status.
	reply   string // Upload body.
}

func (s *richDesk) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	switch {
	case r.Header.Get("Authorization") != "Bearer secret":
		w.WriteHeader(401)
	case r.Method == "POST" && r.URL.Path == "/v2/team/attachments":
		s.uploads = append(s.uploads, r.Header.Get("Content-Type"))
		s.keys = append(s.keys, r.Header.Get("Idempotency-Key"))
		if s.status != 0 {
			w.WriteHeader(s.status)
		}
		io.WriteString(w, s.reply)
	case r.Method == "POST" && r.URL.Path == "/v2/team/asks":
		var ask map[string]any
		_ = json.Unmarshal(body, &ask)
		s.asks = append(s.asks, ask)
		io.WriteString(w, `{"workspace_id":"team","ask_id":"a","thread_id":"t"}`)
	default:
		w.WriteHeader(404)
	}
}

func startRichDesk(t *testing.T, s *richDesk) *Desk {
	t.Helper()
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	t.Setenv("DESK_TEST", "secret")
	d, err := NewDriver(config.ChannelConfig{Driver: "anx_desk", Options: map[string]any{
		"desk_url": server.URL, "workspace_id": "team", "token_env": "DESK_TEST", "require_options": true,
	}}, Dependencies{})
	if err != nil {
		t.Fatal(err)
	}
	return d.(*Desk)
}

func checklist() types.DeliverRequest {
	return types.DeliverRequest{DeliveryID: "d", Envelope: types.Envelope{
		Question: "Which fixes ship?",
		Items:    []types.ChecklistItem{{ID: "a", Label: "Retry fix", Recommended: true}, {ID: "b", Label: "New copy", Consequence: "Users see it"}},
	}}
}

func image(t *testing.T, name, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDeskRichPassThrough(t *testing.T) {
	s := &richDesk{reply: `{"id":"att_new"}`}
	d := startRichDesk(t, s)
	q := checklist()
	q.Envelope.DashboardLinks = []types.DashboardLink{{Slug: "latency", PanelID: "p1"}}
	q.Envelope.Visuals = []json.RawMessage{json.RawMessage(`{"type":"bar","values":[1,2]}`)}
	q.Envelope.Attachments = []types.Attachment{{ID: "att_old", Caption: "Before"}, {Path: image(t, "after.bin", pngHeader+"data"), Role: "after"}}
	for range 2 {
		if _, err := d.Deliver(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	var want map[string]any
	_ = json.Unmarshal([]byte(`{
		"attachments":[{"id":"att_old","caption":"Before"},{"id":"att_new","role":"after"}],
		"dashboard_links":[{"slug":"latency","panel_id":"p1"}],
		"visuals":[{"type":"bar","values":[1,2]}],
		"items":[{"id":"a","label":"Retry fix","recommended":true},{"id":"b","label":"New copy","consequence":"Users see it"}]}`), &want)
	for key, value := range want {
		if !reflect.DeepEqual(s.asks[0][key], value) {
			t.Errorf("%s = %v, want %v", key, s.asks[0][key], value)
		}
	}
	if !reflect.DeepEqual(s.uploads, []string{"image/png", "image/png"}) || s.keys[0] == "" || s.keys[0] != s.keys[1] {
		t.Errorf("uploads = %v, keys = %v", s.uploads, s.keys)
	}

	// A notice carries none of it, so a lost file cannot block an alert.
	q.Notification = true
	q.Envelope.Attachments[1].Path = "/missing.png"
	if _, err := d.Deliver(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	plain := checklist()
	plain.Envelope.Items = nil
	plain.Notification = true
	if _, err := d.Deliver(t.Context(), plain); err != nil {
		t.Fatal(err)
	}
	for _, ask := range s.asks[2:] {
		for key := range want {
			if _, ok := ask[key]; ok {
				t.Errorf("unexpected %s in %v", key, ask)
			}
		}
	}
}

func TestDeskAttachmentFailuresAreLoud(t *testing.T) {
	good := image(t, "a.webp", "RIFF\x00\x00\x00\x00WEBPVP8 ")
	for _, tc := range []struct {
		name, path, reply, want string
		status                  int
		class                   error
	}{
		{name: "missing", path: "/missing.png", want: "no such file", class: types.ErrRejected},
		{name: "directory", path: t.TempDir(), want: "regular file", class: types.ErrRejected},
		{name: "text", path: image(t, "fake.png", "hello"), want: "not a PNG", class: types.ErrRejected},
		{name: "large", path: image(t, "big.png", pngHeader+strings.Repeat("a", maxDeskAttachment)), want: "4 MiB", class: types.ErrRejected},
		{name: "refused", path: good, status: 422, want: "upload attachment", class: types.ErrRejected},
		{name: "forbidden", path: good, status: 403, want: "HTTP 403", class: types.ErrRejected},
		{name: "outage", path: good, status: 503, want: "HTTP 503", class: types.ErrTransient},
		{name: "no id", path: good, reply: `{}`, want: "no attachment id", class: types.ErrTransient},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &richDesk{status: tc.status, reply: tc.reply}
			d := startRichDesk(t, s)
			q := checklist()
			q.Envelope.Attachments = []types.Attachment{{Path: tc.path}}
			_, err := d.Deliver(t.Context(), q)
			if !errors.Is(err, tc.class) || !strings.Contains(err.Error(), tc.want) || errors.Is(err, types.ErrUncertain) {
				t.Errorf("Deliver() = %v, want %v with %q", err, tc.class, tc.want)
			}
			if len(s.asks) != 0 {
				t.Error("the ask was sent without its attachment")
			}
		})
	}
}

func TestDeskChecklistSatisfiesStructureGate(t *testing.T) {
	d := startRichDesk(t, &richDesk{})
	var bounce *types.BounceError
	if _, err := d.Deliver(t.Context(), checklist()); err != nil {
		t.Errorf("checklist: %v", err)
	}
	long := checklist()
	long.Envelope.Recommendation = strings.Repeat("a", maxDeskRecommendation+1)
	if _, err := d.Deliver(t.Context(), long); !errors.As(err, &bounce) || len(bounce.Missing) != 1 {
		t.Errorf("long recommendation: %v", err)
	}
	single := checklist()
	single.Envelope.Items = single.Envelope.Items[:1]
	if _, err := d.Deliver(t.Context(), single); !errors.As(err, &bounce) || len(bounce.Missing) != 2 {
		t.Errorf("one item is not a choice: %v", err)
	}
}

func TestDeskItemVerdictsSurvive(t *testing.T) {
	const verdicts = `{"a":"approve","b":{"verdict":"reject","comment":"later"}}`
	decode := func(text string) *types.DeskAnswer {
		var a types.DeskAnswer
		if err := json.Unmarshal([]byte(text), &a); err != nil {
			t.Fatal(err)
		}
		return &a
	}
	for _, tc := range []struct{ text, choice, want string }{
		{`"response_text":"Mixed",`, "Mixed", "Mixed"},
		{``, "", "Item verdicts: " + verdicts},
	} {
		answer := decode(`{` + tc.text + `"assurance":3,"human":"h","item_verdicts":` + verdicts + `}`)
		event, err := DeskEventResult(types.DeskEvent{Kind: "decide", Answer: answer})
		if err != nil || event.State != types.PollAnswered || event.Choice != tc.choice || event.Text != tc.want || string(event.Desk.ItemVerdicts) != verdicts {
			t.Errorf("event = %+v, %v", event, err)
		}
		d := testDesk(t, func(w http.ResponseWriter, r *http.Request) {
			data, _ := json.Marshal(answer)
			io.WriteString(w, `{"asks":[{"ask_id":"a","thread_id":"t","answer":`+string(data)+`}]}`)
		})
		h := receipt{"a", "t"}.handle()
		poll, err := d.Poll(t.Context(), types.PollRequest{Handles: []string{h}})
		if err != nil || poll.Results[h].Text != tc.want || string(poll.Results[h].Desk.ItemVerdicts) != verdicts {
			t.Errorf("poll = %+v, %v", poll, err)
		}
	}
	for _, empty := range []string{`null`, `[]`, `{}`, `{ }`, "[ \n\t ]"} {
		if _, err := DeskEventResult(types.DeskEvent{Kind: "decide", Answer: decode(`{"assurance":3,"item_verdicts":` + empty + `}`)}); err == nil {
			t.Errorf("accepted empty verdicts %s", empty)
		}
	}
}

func TestPacketListsChecklist(t *testing.T) {
	got, err := RenderPacket(checklist())
	if err != nil || !strings.Contains(got, "- Retry fix (a) [recommended]\n- New copy (b) Consequence: Users see it") {
		t.Fatal(got, err)
	}
}
