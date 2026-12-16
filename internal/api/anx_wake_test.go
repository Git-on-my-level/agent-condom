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
