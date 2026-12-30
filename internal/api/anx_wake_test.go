package api_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/api"
)

type wakeService struct {
	service
	calls int
}

func (s *wakeService) WakeANX() { s.calls++ }

func TestStandingANXWake(t *testing.T) {
	s := new(wakeService)
	for _, tc := range []struct {
		secret, key string
		age         time.Duration
		want        int
	}{
		{"", "test", 0, 404}, {"test", "wrong", 0, 401}, {"test", "test", time.Hour, 401}, {"test", "test", 0, 204},
	} {
		t.Setenv("ACDM_ANX_WAKE_SECRET", tc.secret)
		const body = `{"type":"agent_wakeup","answer":"ignored"}`
		req := httptest.NewRequest("POST", "http://127.0.0.1/v1/anx/wake", strings.NewReader(body))
		stamp := strconv.FormatInt(time.Now().Add(-tc.age).Unix(), 10)
		mac := hmac.New(sha256.New, []byte(tc.key))
		mac.Write([]byte(stamp + "." + body))
		req.Header.Set("X-ANX-Timestamp", stamp)
		req.Header.Set("X-ANX-Signature", fmt.Sprintf("sha256=%x", mac.Sum(nil)))
		w := httptest.NewRecorder()
		api.NewHandler(s).ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("status %d, want %d", w.Code, tc.want)
		}
	}
	if s.calls != 1 {
		t.Fatalf("woke %d times", s.calls)
	}
}

func TestDeskV2WakeAuthenticatesRawMetadata(t *testing.T) {
	t.Setenv("ACDM_ANX_WAKE_SECRET", "secret")
	s := new(wakeService)
	h := api.NewHandler(s)
	const body = `{ "schema": "anx.desk.wake.v2", "delivery_id":"evt1", "seq":42, "workspace_id":"ws", "thread_id":"t","ask_id":"a","kind":"reply","version":2,"proposal_revision":1,"request_state":{"delivery_id":"local"} }`
	stamp := strconv.FormatInt(time.Now().Unix(), 10)
	for _, tc := range []struct {
		posted, signed string
		want           int
	}{
		{body, body, 204}, {body + " ", body, 401}, {body, "", 401}, {`{"schema":"wrong"}`, `{"schema":"wrong"}`, 400},
	} {
		req := httptest.NewRequest("POST", "http://127.0.0.1/v1/anx/wake", strings.NewReader(tc.posted))
		mac := hmac.New(sha256.New, []byte("secret"))
		mac.Write([]byte(stamp + "." + tc.signed))
		req.Header.Set("X-ANX-Delivery", "evt1")
		req.Header.Set("X-ANX-Timestamp", stamp)
		req.Header.Set("X-ANX-Signature", fmt.Sprintf("sha256=%x", mac.Sum(nil)))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Fatalf("got %d, want %d", w.Code, tc.want)
		}
	}
	if s.calls != 1 {
		t.Fatal(s.calls)
	}
}
