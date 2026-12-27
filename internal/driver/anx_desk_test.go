package driver

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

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
				len(a.Options) != 2 || a.Options[1].Label != "Go" || a.Options[1].Value != "Go" || len(a.Links) != 1 || a.Links[0].URL != "https://review.example" {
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
	q := types.DeliverRequest{DeliveryID: key, AnswerToken: "private", RenderedPacket: "private", Notice: "alert", Envelope: types.Envelope{Kind: "human_gate", Question: "Merge?", SubjectRef: "multica:SCA-123", Recommendation: "Hold", Evidence: map[string]any{"alternatives": []string{"Go"}, "why": "QA", "impact": "Risk", "situation": "Pending", "review_links": []reviewLink{{"Review", "https://review.example"}}}}}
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
		if r.Method != "GET" || r.URL.Path != "/v2/team/asks" || r.URL.Query().Get("ids") != "a,b,c,d,e" || r.URL.Query().Get("wait") != "30s" {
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
		if a.State != types.PollAnswered || a.By != by || a.Text != "Yes" || a.Desk == nil || a.Desk.Assurance != 3-i {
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
		case "/v2/team/asks/thread/relay", "/v2/team/asks/thread/witness":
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
