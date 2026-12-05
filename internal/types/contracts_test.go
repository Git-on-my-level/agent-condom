package types_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
	"github.com/oklog/ulid/v2"
)

func TestDriverJSON(t *testing.T) {
	handle := "handle-1"
	for _, tc := range []struct {
		value any
		want  string
	}{
		{types.FindResponse{}, `{"handle":null}`},
		{types.FindResponse{Handle: &handle}, `{"handle":"handle-1"}`},
		{types.DeliverResponse{Status: types.DeliveryDeferred}, `{"status":"deferred"}`},
		{types.DeliverResponse{Status: types.DeliveryDelivered, Handle: handle, URL: "https://example.com/ask/1"}, `{"status":"delivered","handle":"handle-1","url":"https://example.com/ask/1"}`},
		{types.WithdrawRequest{Handle: handle, Reason: "answered", Options: map[string]any{"tag": "primary"}}, `{"handle":"handle-1","reason":"answered","options":{"tag":"primary"}}`},
		{types.WithdrawResponse{OK: true}, `{"ok":true}`},
		{types.OpenCountResponse{Open: 3}, `{"open":3}`},
		{types.PollResponse{Results: map[string]types.PollResult{handle: {State: types.PollAnswered, Choice: "approve", Text: "Proceed", By: "member-1"}}}, `{"results":{"handle-1":{"state":"answered","choice":"approve","text":"Proceed","by":"member-1"}}}`},
	} {
		got, err := json.Marshal(tc.value)
		if err != nil || string(got) != tc.want {
			t.Errorf("%T: got %s (%v), want %s", tc.value, got, err, tc.want)
		}
	}
	for _, class := range []error{types.ErrTransient, types.ErrPermanent, types.ErrUncertain} {
		if !errors.Is(fmt.Errorf("driver: %w", class), class) {
			t.Errorf("driver classification %v did not survive wrapping", class)
		}
	}
}

func TestReceiptJSON(t *testing.T) {
	index := 0
	judged := types.Judged{
		Outcome: types.OutcomeEscalate, Urgency: types.UrgencyBlocking, Source: types.SourceJudge,
		JudgeIndex: &index, JudgeRaw: json.RawMessage(`{"outcome":"auto_answer"}`),
	}
	data, err := json.Marshal(judged)
	if err != nil {
		t.Fatal(err)
	}
	var roundTrip types.Judged
	if err := json.Unmarshal(data, &roundTrip); err != nil {
		t.Fatal(err)
	}
	if roundTrip.JudgeIndex == nil || *roundTrip.JudgeIndex != 0 || string(roundTrip.JudgeRaw) != string(judged.JudgeRaw) {
		t.Fatalf("raw first judge attempt was lost: %s", data)
	}

	delivery, err := json.Marshal(types.Delivery{AnswerTokenHash: "sensitive"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(delivery), "sensitive") || strings.Contains(string(delivery), "answer_token_hash") {
		t.Errorf("serialized delivery exposed answer token hash: %s", delivery)
	}
}

func TestFakeClock(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c := types.NewFakeClock(now)
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.Advance(time.Second)
			_ = c.Now()
		}()
	}
	wg.Wait()
	if got := c.Now(); !got.Equal(now.Add(20 * time.Second)) {
		t.Errorf("Now() after concurrent advances = %v", got)
	}
	c.Set(now)
	if got := c.Now(); !got.Equal(now) {
		t.Errorf("Now() after Set = %v, want %v", got, now)
	}
}

func TestNewEscalationID(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(123 * time.Millisecond)
	const node = "node-a"
	id := types.NewEscalationID(node, now)
	suffix, ok := strings.CutPrefix(id, node+"-")
	if !ok {
		t.Fatalf("ID %q lacks owner prefix", id)
	}
	parsed, err := ulid.ParseStrict(suffix)
	if err != nil || parsed.Time() != uint64(now.UnixMilli()) {
		t.Fatalf("ULID %q did not encode the input time: %v", suffix, err)
	}
	if another := types.NewEscalationID(node, now); another == id {
		t.Errorf("duplicate IDs for the same millisecond: %q", id)
	}
}
