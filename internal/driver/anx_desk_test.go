package driver

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func testDesk(t *testing.T, h http.HandlerFunc) *Desk {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" || r.Header.Get("Content-Type") != "application/json" || !strings.HasPrefix(r.URL.Path, "/v2/team/") {
			t.Error("incorrect headers or workspace")
		}
		h(w, r)
	}))
	t.Cleanup(s.Close)
	t.Setenv("DESK_TEST", "secret")
	d, err := NewDriver(config.ChannelConfig{Driver: "anx_desk", Options: map[string]any{"base_url": s.URL + "/", "workspace": "team", "token_env": "DESK_TEST", "webhook_url": "https://hook.example"}}, Dependencies{})
	if err != nil {
		t.Fatal(err)
	}
	return d.(*Desk)
}

func TestDeskDeliver(t *testing.T) {
	const key = "delivery:1&2"
	const reply = `{"workspace_id":"team","thread_id":"thread","ask_id":"ask"}`
	var posts, finds atomic.Int32
	d := testDesk(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/team/asks" {
			t.Error(r.URL)
		}
		if r.Method == "GET" {
			finds.Add(1)
			if r.URL.Query().Get("key") != key {
				t.Error(r.URL)
			}
			if posts.Load() == 0 {
				w.WriteHeader(404)
				return
			}
		} else {
			b, _ := io.ReadAll(r.Body)
			var a struct {
				Key                                                 string `json:"idempotency_key"`
				Subject                                             string `json:"subject_ref"`
				Webhook                                             string `json:"webhook_url"`
				Options                                             []struct{ Label, Value string }
				Links                                               []reviewLink `json:"review_links"`
				Title, Body, Recommendation, Why, Situation, Impact string
				Approval                                            bool
			}
			if r.Method != "POST" || r.Header.Get("Idempotency-Key") != key || json.Unmarshal(b, &a) != nil || a.Key != key || a.Subject != "multica:SCA-123" || a.Webhook != "https://hook.example" ||
				a.Title != "Merge?" || !strings.Contains(a.Body, "alert") || strings.Contains(string(b), "private") || a.Recommendation != "Hold" || a.Why != "QA" || a.Impact != "Risk" || a.Situation != "Pending" || !a.Approval ||
				len(a.Options) != 2 || a.Options[1].Label != "Return to sender" || a.Options[0].Label != "Go" || a.Options[0].Value != "Go" || len(a.Links) != 1 || a.Links[0].URL != "https://review.example" {
				t.Errorf("request %s", b)
			}
			if posts.Add(1) == 1 {
				w.WriteHeader(502)
				return
			}
		}
		io.WriteString(w, reply)
	})
	ctx := t.Context()
	if f, err := d.Find(ctx, types.FindRequest{DeliveryID: key}); err != nil || f.Handle != nil {
		t.Fatal(f, err)
	}
	q := types.DeliverRequest{Judged: types.Judged{ReturnOption: "Return to sender"}, DeliveryID: key, AnswerToken: "private", RenderedPacket: "private", Notice: "alert", Envelope: types.Envelope{Kind: "human_gate", Question: "Merge?", SubjectRef: "multica:SCA-123", Recommendation: "Hold", Evidence: map[string]any{"alternatives": []string{"Go"}, "why": "QA", "impact": "Risk", "situation": "Pending", "review_links": []reviewLink{{"Review", "https://review.example"}}}}}
	for range 2 {
		got, err := d.Deliver(ctx, q)
		if err != nil || got.Status != types.DeliveryDelivered || got.Handle != (receipt{"ask", "thread"}).handle() {
			t.Fatal(got, err)
		}
	}
	if posts.Load() != 2 || finds.Load() != 2 {
		t.Fatal("expected one recovery and one explicit same-key retry")
	}
}

func TestDeskUncertain(t *testing.T) {
	d := testDesk(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			w.WriteHeader(404)
			return
		}
		io.WriteString(w, "null")
	})
	if _, err := d.Deliver(t.Context(), types.DeliverRequest{DeliveryID: "x"}); !errors.Is(err, types.ErrUncertain) {
		t.Fatal(err)
	}
}

func TestDeskPoll(t *testing.T) {
	d := testDesk(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/v2/team/asks" || r.URL.Query().Get("ids") != "a,b,c,d,e" || r.URL.Query().Get("wait") != "0s" {
			t.Error(r.URL)
		}
		io.WriteString(w, `{"asks":[
 {"ask_id":"a","thread_id":"t","answer":{"response_text":"Yes","assurance":3,"human":"H","created_at":"2026-12-26T00:00:00Z"}},
 {"ask_id":"b","thread_id":"t","answer":{"response_text":"Yes","assurance":2,"witness":"W"}},
 {"ask_id":"c","thread_id":"t","answer":{"response_text":"Yes","assurance":1,"relayer":"R","evidence":"t3:1"}},
 {"ask_id":"d","thread_id":"t","closed_at":null},
 {"ask_id":"e","thread_id":"t","closed_at":"2026-12-26T00:00:00Z"},
 {"ask_id":"a","thread_id":"wrong","answer":{"response_text":"No","assurance":3}}]}`)
	})
	var h []string
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		h = append(h, receipt{id, "t"}.handle())
	}
	p, err := d.Poll(t.Context(), types.PollRequest{Handles: h})
	if err != nil || len(p.Results) != 5 {
		t.Fatal(p, err)
	}
	for i, by := range []string{"H", "W", "R"} {
		a := p.Results[h[i]]
		if a.State != types.PollAnswered || a.By != by || a.Choice != "Yes" || a.Text != "Yes" || a.Desk == nil || a.Desk.Assurance != 3-i {
			t.Fatal(a)
		}
	}
	if p.Results[h[2]].Desk.Evidence != "t3:1" || p.Results[h[3]].State != types.PollOpen || p.Results[h[4]].State != types.PollDismissed {
		t.Fatal(p)
	}
}

func TestDeskActions(t *testing.T) {
	const link = "https://t3.example/thread/1"
	var calls atomic.Int32
	d := testDesk(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method == "GET" && r.URL.Path == "/v2/team/asks/open-count" {
			io.WriteString(w, `{"open_count":3}`)
			return
		}
		if r.Method != "POST" {
			t.Error(r.Method)
		}
		want := map[string]any{"answer": "Hold", "evidence": link, "version": float64(0)}
		switch r.URL.Path {
		case "/v2/team/asks/thread/withdraw":
			want = map[string]any{"reason": "cancel", "version": float64(0)}
		case "/v2/team/asks/thread/relay":
		case "/v2/team/asks/thread/witness":
			delete(want, "answer")
		case "/v2/team/deliveries/claim":
			if calls.Load() == 5 {
				io.WriteString(w, `{"delivery":{"delivery_id":"id"}}`)
			} else {
				io.WriteString(w, `{"delivery":null}`)
			}
			return
		case "/v2/team/deliveries/id/ack":
			io.WriteString(w, `{"status":"acknowledged"}`)
			return
		default:
			t.Error(r.URL)
		}
		var got map[string]any
		if json.NewDecoder(r.Body).Decode(&got) != nil || !reflect.DeepEqual(got, want) {
			t.Error(got)
		}
	})
	ctx := t.Context()
	h := receipt{"a", "thread"}.handle()
	if err := d.Relay(ctx, h, "Hold", " "); err == nil || calls.Load() != 0 {
		t.Fatal("empty evidence accepted")
	}
	if n, err := d.OpenCount(ctx, types.OpenCountRequest{}); err != nil || n.Open != 3 {
		t.Fatal(n, err)
	}
	if err := d.Withdraw(ctx, types.WithdrawRequest{Handle: h, Reason: "cancel"}); err != nil {
		t.Fatal(err)
	}
	if err := d.Relay(ctx, h, "Hold", link); err != nil {
		t.Fatal(err)
	}
	if err := d.Witness(ctx, h, "Hold", link); err != nil {
		t.Fatal(err)
	}
	if v, err := d.Claim(ctx); err != nil || v["delivery_id"] != "id" {
		t.Fatal(v, err)
	}
	if err := d.Ack(ctx, "id"); err != nil {
		t.Fatal(err)
	}
	if v, err := d.Claim(ctx); err != nil || v != nil {
		t.Fatal(v, err)
	}
}

func TestDeskChannelConfig(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/v2/ws_test/asks/open-count" || r.Header.Get("Authorization") != "Bearer anxd_test" {
			t.Error("incorrect channel scope or token")
		}
		io.WriteString(w, `{"open_count":0}`)
	}))
	defer s.Close()
	t.Setenv("ANX_DESK_TOKEN", "anxd_test")
	t.Setenv("ACDM_ANX_TOKEN", "other")
	file := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(file, []byte(fmt.Sprintf(`
[channel.anx]
driver = "anx_desk"
home = "*"
[channel.anx.options]
desk_url = %q
workspace_id = "ws_test"
`, s.URL)), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	ch := cfg.Channels["anx"]
	d, err := NewDriver(ch, Dependencies{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.OpenCount(t.Context(), types.OpenCountRequest{}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"base_url", "workspace", "token_env"} {
		ch.Options[key] = "ACDM_TEST_MISSING"
		t.Setenv("ACDM_TEST_MISSING", "")
		if _, err := NewDriver(ch, Dependencies{}); err == nil {
			t.Errorf("accepted conflicting or missing %s", key)
		}
		delete(ch.Options, key)
	}
}

func TestDeskHTTPFailures(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   error
	}{
		{400, types.ErrRejected}, {401, types.ErrPermanent}, {403, types.ErrPermanent},
		{409, types.ErrRejected}, {422, types.ErrRejected}, {429, types.ErrTransient},
		{503, types.ErrUncertain},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			var finds atomic.Int32
			d := testDesk(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					finds.Add(1)
				}
				http.Error(w, "secret", tc.status)
			})
			got, err := d.Deliver(t.Context(), types.DeliverRequest{DeliveryID: "d", Envelope: types.Envelope{Question: "Ship?"}})
			var wantFinds int32
			if tc.want == types.ErrUncertain {
				wantFinds = 1
			}
			if !errors.Is(err, tc.want) || strings.Contains(err.Error(), "secret") || got.Status != "" || finds.Load() != wantFinds {
				t.Fatalf("deliver=%+v err=%v finds=%d", got, err, finds.Load())
			}
			if tc.status == 409 {
				if err := d.Witness(t.Context(), receipt{"a", "t"}.handle(), "Hold", "wrong evidence"); !errors.Is(err, types.ErrRejected) {
					t.Fatal(err)
				}
				if err := d.Withdraw(t.Context(), types.WithdrawRequest{Handle: receipt{"a", "t"}.handle(), Reason: "cancel"}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.status == 401 || tc.status == 403 || tc.status == 503 {
				want := types.ErrPermanent
				if tc.status == 503 {
					want = types.ErrTransient
				}
				if _, err := d.Poll(t.Context(), types.PollRequest{Handles: []string{receipt{"a", "t"}.handle()}}); !errors.Is(err, want) {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestDeskWithdrawHTTPStatus(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   error
	}{
		{404, nil}, {409, nil}, {410, nil},
		{400, types.ErrPermanent}, {403, types.ErrPermanent}, {422, types.ErrPermanent},
		{429, types.ErrTransient}, {503, types.ErrUncertain},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			d := testDesk(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
			})
			err := d.Withdraw(t.Context(), types.WithdrawRequest{Handle: receipt{"a", "t"}.handle()})
			if !errors.Is(err, tc.want) {
				t.Fatalf("withdraw HTTP %d: got %v, want %v", tc.status, err, tc.want)
			}
		})
	}
}

func TestDeskPollBatches(t *testing.T) {
	var calls atomic.Int32
	d := testDesk(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		ids := strings.Split(r.URL.Query().Get("ids"), ",")
		if len(ids) > 100 || r.URL.Query().Get("wait") != "0s" {
			http.Error(w, "invalid poll", 400)
			return
		}
		var asks []receipt
		for _, id := range ids {
			asks = append(asks, receipt{id, "t"})
		}
		json.NewEncoder(w).Encode(map[string]any{"asks": asks})
	})
	var handles []string
	for i := range 101 {
		handles = append(handles, receipt{fmt.Sprint(i), "t"}.handle())
	}
	p, err := d.Poll(t.Context(), types.PollRequest{Handles: handles})
	if err != nil || calls.Load() != 2 || len(p.Results) != len(handles) {
		t.Fatalf("calls=%d results=%d err=%v", calls.Load(), len(p.Results), err)
	}
}

func TestDeskRejectsWrongWorkspaceReceipt(t *testing.T) {
	d := testDesk(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"workspace_id":"other","thread_id":"t","ask_id":"a"}`)
	})
	if got, err := d.Deliver(t.Context(), types.DeliverRequest{DeliveryID: "d"}); !errors.Is(err, types.ErrUncertain) || got.Handle != "" {
		t.Fatal(got, err)
	}
	if got, err := d.Find(t.Context(), types.FindRequest{DeliveryID: "d"}); !errors.Is(err, types.ErrTransient) || got.Handle != nil {
		t.Fatal(got, err)
	}
}

func TestDeskChoiceRoundTrip(t *testing.T) {
	choice := strings.Repeat("Keep the existing policy. ", 14) + "Review again Friday."
	d := testDesk(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var ask struct {
				Recommendation string
				Options        []deskOption
			}
			if err := json.NewDecoder(r.Body).Decode(&ask); err != nil || ask.Recommendation != "Ship" || len(ask.Options) != 2 || ask.Options[0].Label != "Ship" || !ask.Options[0].Recommended || ask.Options[1].Label != choice || ask.Options[1].Value != choice {
				t.Errorf("unexpected choices: %+v, %v", ask, err)
			}
			io.WriteString(w, `{"workspace_id":"team","thread_id":"t","ask_id":"a"}`)
			return
		}
		fmt.Fprintf(w, `{"asks":[{"ask_id":"a","thread_id":"t","answer":{"response_text":%q,"assurance":3,"human":"operator"}}]}`, choice)
	})
	result, err := d.Deliver(t.Context(), types.DeliverRequest{DeliveryID: "d", Envelope: types.Envelope{
		Question: "Ship?", Recommendation: "Ship", Default: choice, Evidence: map[string]any{"alternatives": []string{" Ship ", choice}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	poll, err := d.Poll(t.Context(), types.PollRequest{Handles: []string{result.Handle}})
	if got := poll.Results[result.Handle]; err != nil || got.Choice != choice || got.Text != choice {
		t.Fatal(got, err)
	}
}

func TestDeskIgnoresLegacyV1EventHandles(t *testing.T) {
	var calls atomic.Int32
	d := testDesk(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if got := r.URL.Query().Get("ids"); got != "a1" {
			t.Errorf("expected only Desk id a1, got %q", got)
		}
		io.WriteString(w, `{"asks":[{"ask_id":"a1","thread_id":"t1"}]}`)
	})
	deskHandle := receipt{Ask: "a1", Thread: "t1"}.handle()
	legacyHandle := "event:ev_798354a908d3eb8183e7e2b31a59436b"
	p, err := d.Poll(t.Context(), types.PollRequest{Handles: []string{legacyHandle, deskHandle}})
	if err != nil || calls.Load() != 1 || len(p.Results) != 1 || p.Results[deskHandle].State != types.PollOpen {
		t.Fatalf("calls=%d results=%+v err=%v", calls.Load(), p.Results, err)
	}
	pOnlyLegacy, err := d.Poll(t.Context(), types.PollRequest{Handles: []string{legacyHandle}})
	if err != nil || calls.Load() != 1 || len(pOnlyLegacy.Results) != 0 {
		t.Fatalf("legacy-only poll should skip HTTP call: calls=%d results=%+v err=%v", calls.Load(), pOnlyLegacy.Results, err)
	}
	if err := d.Withdraw(t.Context(), types.WithdrawRequest{Handle: legacyHandle, Reason: "moot"}); err != nil || calls.Load() != 1 {
		t.Fatalf("legacy withdraw should no-op: calls=%d err=%v", calls.Load(), err)
	}
}

func TestDeskStructuredBrief(t *testing.T) {
	deadline := time.Date(2026, 12, 31, 14, 0, 0, 0, time.UTC)
	humanBy := deadline.Add(168 * time.Hour)
	d := testDesk(t, func(w http.ResponseWriter, r *http.Request) {
		var a struct {
			Title, Body, Situation, Recommendation, Supersedes string
			IfNoAnswer                                         string            `json:"if_no_answer"`
			ExpiresAt                                          time.Time         `json:"expires_at"`
			SupportsReplies                                    bool              `json:"supports_replies"`
			State                                              map[string]string `json:"request_state"`
			Options                                            []deskOption
			Evidence                                           []evidenceItem
		}
		if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
			t.Error(err)
		}
		want := deskOption{ID: "b", Label: "Limit", Value: "lan", Recommended: true, Consequence: "Internal only", Reversibility: "easy"}
		if a.Title != "Proceed?" || a.Body != "Details" || a.Situation != "Pending" || a.Recommendation != "lan" || a.Supersedes != "old" || a.IfNoAnswer != "Stop" || !a.ExpiresAt.Equal(humanBy) || !a.SupportsReplies || a.State["escalation_id"] != "e" || a.State["delivery_id"] != "d" || len(a.Options) != 1 || a.Options[0] != want ||
			!reflect.DeepEqual(a.Evidence, []evidenceItem{{"blast_radius", "3"}, {"paths", `["a","b"]`}, {"requested_deadline", "today"}}) {
			t.Errorf("%+v", a)
		}
		io.WriteString(w, `{"workspace_id":"team","ask_id":"a","thread_id":"t"}`)
	})
	q := types.DeliverRequest{DeliveryID: "d", EscalationID: "e", HumanBy: &humanBy, SupersedesHandle: receipt{"a0", "old"}.handle(), Envelope: types.Envelope{
		Question: "Proceed?", Recommendation: "lan", Default: "Hold", Deadline: &deadline, Evidence: map[string]any{
			"situation": "Pending", "details": "Details", "supports_replies": true, "if_no_answer": "Stop", "proposed_default": "Cancel",
			"alternatives": []string{"ignore"}, "options": []any{map[string]any{"id": "b", "label": "Limit", "value": "lan", "consequence": "Internal only", "reversibility": "easy"}},
			"blast_radius": 3, "paths": []string{"a", "b"}, "requested_deadline": "today",
		},
	}}
	if _, err := d.Deliver(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	q.Envelope.Recommendation = ""
	q.Envelope.Evidence["options"] = []deskOption{{Label: "Recommended choice", Recommended: true}}
	if _, rec, err := deskOptions(q); err != nil || rec != "Recommended choice" {
		t.Fatal(rec, err)
	}
}

func TestDeskV21Poll(t *testing.T) {
	d := testDesk(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"asks":[
 {"ask_id":"a","thread_id":"t","version":3,"proposal_revision":2,"answer":{"option_id":"opt_b","value":"lan","response_text":"LAN only","comment":"Later","proposal_revision":2,"assurance":3,"human":"h"}},
 {"ask_id":"b","thread_id":"t","version":4,"pending_follow_up":{"body":"Why?","version":4}},
 {"ask_id":"c","thread_id":"t","expired":true,"answer":{"assurance":3,"response_text":"Yes"}},
 {"ask_id":"d","thread_id":"t","expired":true}]}`)
	})
	handles := []string{receipt{"a", "t"}.handle(), receipt{"b", "t"}.handle(), receipt{"c", "t"}.handle(), receipt{"d", "t"}.handle()}
	p, err := d.Poll(t.Context(), types.PollRequest{Handles: handles})
	if err != nil {
		t.Fatal(err)
	}
	a, b, c, exp := p.Results[handles[0]], p.Results[handles[1]], p.Results[handles[2]], p.Results[handles[3]]
	if a.Version != 3 || a.ProposalRevision != 2 || a.Choice != "lan" || a.Text != "LAN only" || a.Desk.OptionID != "opt_b" || a.Desk.Comment != "Later" || a.Desk.ProposalRevision != 2 ||
		b.State != types.PollOpen || b.PendingFollowUp.Body != "Why?" || b.PendingFollowUp.Version != 4 ||
		!c.Expired || c.State != types.PollAnswered || c.Text != "Yes" ||
		!exp.Expired || exp.State != types.PollOpen || exp.Desk != nil {
		t.Fatal(p)
	}
}

func TestDeskConversation(t *testing.T) {
	keys := make(chan string, 3)
	d := testDesk(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			if r.URL.Path != "/v2/team/events" || r.URL.Query().Get("wait") != "30s" || r.URL.Query().Get("after") != "0" {
				t.Error(r.URL)
			}
			io.WriteString(w, `{"events":[{"seq":1,"workspace_id":"team","ask_id":"a","thread_id":"t","kind":"answer.corrected","answer":{"assurance":3,"option_id":"b","response_text":"hold","comment":"wait","proposal_revision":1}}],"next_cursor":1,"has_more":true}`)
			return
		}
		var v map[string]any
		key := r.Header.Get("Idempotency-Key")
		if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&v) != nil || v["body"] != "Update" || v["version"] != float64(2) || key == "" || v["request_key"] != key {
			t.Error(v)
		}
		keys <- key
		switch r.URL.Path {
		case "/v2/team/asks/t/reply":
		case "/v2/team/asks/t/revise":
			if v["title"] != "Changed" {
				t.Error(v)
			}
			w.WriteHeader(409)
		default:
			t.Error(r.URL)
		}
	})
	ctx := t.Context()
	page, err := d.Events(ctx, 0, 30*time.Second)
	if err != nil || page.NextCursor != 1 || !page.HasMore || len(page.Events) != 1 || page.Events[0].Answer.Comment != "wait" {
		t.Fatal(page, err)
	}
	h := receipt{"a", "t"}.handle()
	for range 2 {
		if err := d.Reply(ctx, h, "Update", 2); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Revise(ctx, h, map[string]any{"body": "Update", "title": "Changed"}, 2); !errors.Is(err, ErrDeskConflict) {
		t.Fatal(err)
	}
	a, b, c := <-keys, <-keys, <-keys
	if a != b || a == c {
		t.Fatal(a, b, c)
	}
}

func TestDeskOptionsFromJudgeAndNoPlaceholderDefault(t *testing.T) {
	t.Run("judge options populate Desk choices and skip placeholder default", func(t *testing.T) {
		q := types.DeliverRequest{
			DeliveryID: "d1",
			Envelope: types.Envelope{
				Question: "Approve the redesigned reminder?",
				Default:  "Hold pending answer",
			},
			Judged: types.Judged{
				ReturnOption:   "Not mine",
				Recommendation: "Long prose paragraph explaining the tradeoffs in detail.",
				Options: []types.DecisionOption{
					{Label: "Approve redesign", Recommended: true, Consequence: "Publishes draft PR #29737"},
					{Label: "Keep in draft", Consequence: "Retains current reminder"},
				},
			},
		}
		choices, rec, err := deskOptions(q)
		if err != nil {
			t.Fatal(err)
		}
		if rec != "Approve redesign" {
			t.Fatalf("rec = %q, want %q", rec, "Approve redesign")
		}
		want := []deskOption{
			{Label: "Approve redesign", Value: "Approve redesign", Recommended: true, Consequence: "Publishes draft PR #29737"},
			{Label: "Keep in draft", Value: "Keep in draft", Consequence: "Retains current reminder"},
			{Label: "Not mine", Value: "Not mine"},
		}
		if !reflect.DeepEqual(choices, want) {
			t.Fatalf("choices = %+v, want %+v", choices, want)
		}
	})

	t.Run("explicit evidence options override judge options", func(t *testing.T) {
		q := types.DeliverRequest{
			DeliveryID: "d2",
			Envelope: types.Envelope{
				Question: "Pick A or B?",
				Default:  "Hold pending answer",
				Evidence: map[string]any{
					"options": []map[string]any{{"id": "opt_a", "label": "Option A", "value": "option_a", "recommended": true}},
				},
			},
			Judged: types.Judged{
				Options: []types.DecisionOption{{Label: "Judge option"}},
			},
		}
		choices, rec, err := deskOptions(q)
		if err != nil || rec != "Option A" || len(choices) != 1 || choices[0].Label != "Option A" {
			t.Fatalf("choices = %+v rec = %q err = %v", choices, rec, err)
		}
	})

	t.Run("placeholder default is omitted when no options exist", func(t *testing.T) {
		q := types.DeliverRequest{
			DeliveryID: "d3",
			Envelope: types.Envelope{
				Question: "Open question?",
				Default:  "Hold pending answer",
			},
			Judged: types.Judged{ReturnOption: "Not mine"},
		}
		choices, _, err := deskOptions(q)
		if err != nil {
			t.Fatal(err)
		}
		want := []deskOption{{Label: "Not mine", Value: "Not mine"}}
		if !reflect.DeepEqual(choices, want) {
			t.Fatalf("choices = %+v, want %+v", choices, want)
		}
	})

	t.Run("caller-supplied evidence options filter out placeholder default", func(t *testing.T) {
		q := types.DeliverRequest{
			DeliveryID: "d4",
			Envelope: types.Envelope{
				Question: "Ship?",
				Evidence: map[string]any{
					"options": []map[string]any{
						{"label": "Hold pending answer"},
						{"label": "Ship now", "consequence": "Deploys immediately", "recommended": true},
						{"label": "Wait", "consequence": "Keeps current build"},
					},
				},
			},
		}
		choices, rec, err := deskOptions(q)
		if err != nil || rec != "Ship now" || len(choices) != 2 || choices[0].Label != "Ship now" || choices[1].Label != "Wait" {
			t.Fatalf("choices = %+v rec = %q err = %v", choices, rec, err)
		}
	})
}

func TestDeskDeliverStructuredOptionsGate(t *testing.T) {
	var posts atomic.Int32
	var lastBody map[string]any
	d := testDesk(t, func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		_ = json.NewDecoder(r.Body).Decode(&lastBody)
		io.WriteString(w, `{"workspace_id":"team","thread_id":"t","ask_id":"a"}`)
	})
	d.requireOptions = true

	t.Run("bounces non-urgent decision with fewer than 2 real options", func(t *testing.T) {
		q := types.DeliverRequest{
			DeliveryID: "b1",
			Envelope:   types.Envelope{Question: "Approve?", Default: "Hold pending answer"},
			Judged:     types.Judged{Urgency: types.UrgencyAsync, ReturnOption: "Not mine", Recommendation: "Approve"},
		}
		_, err := d.Deliver(t.Context(), q)
		var bounce *types.BounceError
		if !errors.As(err, &bounce) || len(bounce.Missing) != 1 || posts.Load() != 0 {
			t.Fatalf("err=%v posts=%d", err, posts.Load())
		}
	})

	t.Run("bounces non-urgent decision missing option consequences or long recommendation", func(t *testing.T) {
		q := types.DeliverRequest{
			DeliveryID: "b2",
			Envelope:   types.Envelope{Question: "Approve?", Recommendation: strings.Repeat("x", 161)},
			Judged: types.Judged{
				Urgency: types.UrgencyAsync,
				Options: []types.DecisionOption{
					{Label: "Approve", Recommended: true},
					{Label: "Reject"},
				},
			},
		}
		_, err := d.Deliver(t.Context(), q)
		var bounce *types.BounceError
		if !errors.As(err, &bounce) || len(bounce.Missing) != 2 || posts.Load() != 0 {
			t.Fatalf("err=%v missing=%v posts=%d", err, bounce, posts.Load())
		}
	})

	t.Run("delivers valid non-urgent decision with 2+ options, consequences, and <=160 rec", func(t *testing.T) {
		q := types.DeliverRequest{
			DeliveryID: "ok1",
			Envelope:   types.Envelope{Question: "Approve?"},
			Judged: types.Judged{
				Urgency:      types.UrgencyAsync,
				ReturnOption: "Not mine",
				Options: []types.DecisionOption{
					{Label: "Approve", Recommended: true, Consequence: "Publishes PR"},
					{Label: "Keep in draft", Consequence: "Leaves PR untouched"},
				},
			},
		}
		got, err := d.Deliver(t.Context(), q)
		if err != nil || got.Status != types.DeliveryDelivered || posts.Load() != 1 {
			t.Fatalf("got=%+v err=%v posts=%d", got, err, posts.Load())
		}
	})

	t.Run("delivers urgent decision flagged when structure is incomplete", func(t *testing.T) {
		lastBody = nil
		q := types.DeliverRequest{
			DeliveryID: "u1",
			Envelope:   types.Envelope{Question: "Outage fix?", P0: true},
			Judged: types.Judged{
				Urgency:        types.UrgencyBlocking,
				ReturnOption:   "Not mine",
				Recommendation: strings.Repeat("long ", 40),
			},
		}
		got, err := d.Deliver(t.Context(), q)
		if err != nil || got.Status != types.DeliveryDelivered {
			t.Fatalf("got=%+v err=%v", got, err)
		}
		body, _ := lastBody["body"].(string)
		rec, _ := lastBody["recommendation"].(string)
		if !strings.Contains(body, "[Flagged: delivered urgently") || len([]rune(rec)) > 160 {
			t.Fatalf("expected flagged urgent body and <=160 rec, got body=%q rec_len=%d", body, len([]rune(rec)))
		}
	})

	t.Run("bounces non-urgent decision when Not mine is one of only 2 options even without ReturnOption", func(t *testing.T) {
		q := types.DeliverRequest{
			DeliveryID: "b3",
			Envelope: types.Envelope{
				Question:       "Approve?",
				Recommendation: "Proceed",
				Evidence: map[string]any{
					"options": []map[string]any{
						{"label": "Proceed", "consequence": "Runs now", "recommended": true},
						{"label": "Not mine", "consequence": "Returns ask"},
					},
				},
			},
			Judged: types.Judged{Urgency: types.UrgencyAsync},
		}
		_, err := d.Deliver(t.Context(), q)
		var bounce *types.BounceError
		if !errors.As(err, &bounce) || len(bounce.Missing) != 1 {
			t.Fatalf("expected bounce when Not mine is counted out, got err=%v", err)
		}
	})

	t.Run("skips gate on bounce-loop notifications and preserves unstructured_urgent even with 12 facts", func(t *testing.T) {
		lastBody = nil
		ev := map[string]any{}
		for i := range 12 {
			ev[fmt.Sprintf("k%02d", i)] = "v"
		}
		q := types.DeliverRequest{
			DeliveryID: "u2",
			Envelope:   types.Envelope{Question: "Outage?", P0: true, Evidence: ev},
			Judged:     types.Judged{Urgency: types.UrgencyBlocking},
		}
		if got, err := d.Deliver(t.Context(), q); err != nil || got.Status != types.DeliveryDelivered {
			t.Fatalf("got=%+v err=%v", got, err)
		}
		facts, _ := lastBody["evidence"].([]any)
		hasFlag := false
		for _, raw := range facts {
			if m, ok := raw.(map[string]any); ok && m["label"] == "unstructured_urgent" {
				hasFlag = true
			}
		}
		if !hasFlag || len(facts) != 12 {
			t.Fatalf("expected unstructured_urgent in 12 facts, got %+v", facts)
		}

		loop := types.DeliverRequest{
			DeliveryID:   "loop-alert",
			Notification: true,
			Envelope:     types.Envelope{Question: "Repeated bounce?"},
			Judged:       types.Judged{Outcome: types.OutcomeBounce, Urgency: types.UrgencyAsync},
		}
		if got, err := d.Deliver(t.Context(), loop); err != nil || got.Status != types.DeliveryDelivered {
			t.Fatalf("expected bounce-loop alert to bypass gate, got=%+v err=%v", got, err)
		}
	})
}

func TestDeskDeliversHandsOnWorkWithoutOptions(t *testing.T) {
	var body map[string]any
	d := testDesk(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		io.WriteString(w, `{"workspace_id":"team","thread_id":"t","ask_id":"a"}`)
	})
	d.requireOptions = true
	steps := "Run `tool doctor`. " + strings.Repeat("Then check the output. ", 12) + "Report the last line."
	options := []types.DecisionOption{{Label: "Run now"}, {Label: "Run later"}}
	for _, tc := range []struct {
		name    string
		env     types.Envelope
		judged  types.Judged
		bounces bool
	}{
		{"promoted chore", types.Envelope{}, types.Judged{JudgeOutcome: types.OutcomeChore, CannotExecute: true}, false},
		{"promoted chore with a default", types.Envelope{Default: "Leave it"}, types.Judged{JudgeOutcome: types.OutcomeChore, CannotExecute: true}, false},
		{"guarded answer with bare options", types.Envelope{}, types.Judged{JudgeOutcome: types.OutcomeAutoAnswer, CannotExecute: true, Options: options}, false},
		{"escalated step", types.Envelope{Recommendation: "Ask the operator"}, types.Judged{JudgeOutcome: types.OutcomeEscalate, CannotExecute: true}, false},
		{"urgent step", types.Envelope{P0: true}, types.Judged{JudgeOutcome: types.OutcomeChore, CannotExecute: true}, false},
		{"mixed request with bare options", types.Envelope{}, types.Judged{JudgeOutcome: types.OutcomeEscalate, CannotExecute: true, Options: options}, true},
		{"normal decision", types.Envelope{}, types.Judged{JudgeOutcome: types.OutcomeEscalate}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body = nil
			tc.env.Question = "Run the diagnostic?"
			tc.judged.Outcome, tc.judged.Urgency, tc.judged.Recommendation = types.OutcomeEscalate, types.UrgencyAsync, steps
			got, err := d.Deliver(t.Context(), types.DeliverRequest{DeliveryID: "d", Envelope: tc.env, Judged: tc.judged})
			var bounce *types.BounceError
			if tc.bounces {
				if !errors.As(err, &bounce) || body != nil {
					t.Fatalf("gate skipped: %+v %v", got, err)
				}
				return
			}
			if err != nil || got.Status != types.DeliveryDelivered {
				t.Fatalf("got %+v, %v", got, err)
			}
			text, _ := body["body"].(string)
			rec, _ := body["recommendation"].(string)
			if !strings.Contains(text, steps) || strings.Contains(text, "Flagged") || rec == "" || len([]rune(rec)) > maxDeskRecommendation {
				t.Fatalf("body=%q recommendation=%q", text, rec)
			}
		})
	}
}

func TestDeskRejectsPublicHTTP(t *testing.T) {
	t.Setenv("ANX_DESK_TOKEN", "anxd_test")
	for _, tc := range []struct {
		url string
		ok  bool
	}{
		{"http://198.51.100.1", false},
		{"http://203.0.113.9:8080", false},
		{"http://0.0.0.0:8080", false},
		{"https://desk.example", true},
		{"http://127.0.0.1:8080", true},
		{"http://10.0.0.5:8080", true},
		{"http://100.64.1.2:8080", true},
	} {
		_, err := NewDriver(config.ChannelConfig{
			Driver: "anx_desk",
			Options: map[string]any{
				"desk_url":     tc.url,
				"workspace_id": "ws_test",
			},
		}, Dependencies{})
		if (err == nil) != tc.ok {
			t.Errorf("NewDriver(%q) = %v, want ok=%t", tc.url, err, tc.ok)
		}
	}
}
