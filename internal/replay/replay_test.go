package replay_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/replay"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

type evaluateFunc func(context.Context, types.CorpusEntry, bool) (types.Judged, string, error)

func (f evaluateFunc) Evaluate(ctx context.Context, entry types.CorpusEntry, rejudge bool) (types.Judged, string, error) {
	return f(ctx, entry, rejudge)
}

func TestMatrix(t *testing.T) {
	dir := t.TempDir()
	first := write(t, dir, "2025-01-01.jsonl", `{"envelope":{"idempotency_key":"1","project":"default","question":"Proceed?"},"decision":"escalate","judge_raw":{"outcome":"escalate"},"urgency":"blocking","route":"first"}
{"envelope":{"idempotency_key":"2","project":"default","question":"Proceed?"},"decision":"auto_answer","urgency":"async"}
{"envelope":{"idempotency_key":"3","project":"default","question":"Proceed?"},"decision":"bounce","urgency":"async"}`)
	write(t, dir, "2025-01-02.jsonl", `{"envelope":{"idempotency_key":"4","project":"default","question":"Proceed?"},"decision":"escalate","urgency":"async","route":"first"}
{"envelope":{"idempotency_key":"5","project":"default","question":"Proceed?"},"decision":"escalate","urgency":"async","route":"first"}
{"envelope":{"idempotency_key":"6","project":"default","question":"Proceed?"},"decision":"escalate","urgency":"blocking"}`)
	write(t, dir, "ignored.txt", "invalid JSON")
	candidates := map[string]replay.Snapshot{
		"1": {Outcome: types.OutcomeAutoAnswer, Urgency: types.UrgencyAsync},
		"2": {Outcome: types.OutcomeEscalate, Urgency: types.UrgencyAsync, Route: "first"},
		"3": {Outcome: types.OutcomeAutoAnswer, Urgency: types.UrgencyAsync},
		"4": {Outcome: types.OutcomeBounce, Urgency: types.UrgencyAsync, Route: "first"},
		"5": {Outcome: types.OutcomeEscalate, Urgency: types.UrgencyAsync, Route: "second"},
		"6": {Outcome: types.OutcomeEscalate, Urgency: types.UrgencyAsync},
	}
	var rejudged int
	evaluator := evaluateFunc(func(_ context.Context, entry types.CorpusEntry, rejudge bool) (types.Judged, string, error) {
		if rejudge {
			rejudged++
		}
		if entry.Envelope.IdempotencyKey == "1" && string(entry.JudgeRaw) != `{"outcome":"escalate"}` {
			t.Fatalf("lost raw judgment: %s", entry.JudgeRaw)
		}
		result := candidates[entry.Envelope.IdempotencyKey]
		return types.Judged{Outcome: result.Outcome, Urgency: result.Urgency}, result.Route, nil
	})
	matrix, err := replay.Run(t.Context(), dir, evaluator, true)
	if err != nil {
		t.Fatal(err)
	}
	if matrix.Evaluated != 6 || rejudged != 6 || matrix.RoutesCompared != 3 {
		t.Fatalf("incorrect coverage: %+v, rejudged %d", matrix, rejudged)
	}
	for _, tc := range []struct {
		deltas []replay.Delta
		keys   string
	}{
		{matrix.Leaks, "13"},
		{matrix.NoiseDelta, "2"},
		{matrix.BounceDelta, "34"},
		{matrix.UrgencyOrRouteDelta, "156"},
	} {
		var keys strings.Builder
		for _, delta := range tc.deltas {
			keys.WriteString(delta.IdempotencyKey)
		}
		if keys.String() != tc.keys {
			t.Errorf("matrix keys = %q, want %q", keys.String(), tc.keys)
		}
	}
	var out bytes.Buffer
	if err := json.NewEncoder(&out).Encode(matrix); err != nil {
		t.Fatal(err)
	}
	var decoded replay.Matrix
	if err := json.Unmarshal(out.Bytes(), &decoded); err != nil || len(decoded.Leaks) != 2 {
		t.Fatalf("JSON matrix = %s, %v", &out, err)
	}
	out.Reset()
	if err := matrix.RenderTable(&out); err != nil || !strings.Contains(out.String(), "URGENCY / ROUTE DELTA") {
		t.Fatalf("table = %s, %v", &out, err)
	}
	if _, err := replay.Run(t.Context(), first, evaluator, false); err != nil || rejudged != 6 {
		t.Fatalf("single file replay = %v, rejudged %d", err, rejudged)
	}
}

func TestRejectsMissingOrMalformedEvidence(t *testing.T) {
	dir := t.TempDir()
	if _, err := replay.Run(t.Context(), dir, nil, false); err == nil {
		t.Fatal("empty corpus was treated as a clean replay")
	}
	file := write(t, dir, "invalid.jsonl", "\n{}\n")
	if _, err := replay.Run(t.Context(), file, nil, false); err == nil || !strings.Contains(err.Error(), "invalid.jsonl:2") {
		t.Fatalf("bad corpus = %v", err)
	}
}

func write(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReplayGuard(t *testing.T) {
	path := write(t, t.TempDir(), "guard.jsonl", `{"envelope":{"idempotency_key":"1","project":"default","question":"Proceed?"},"decision":"bounce","judge_raw":{"outcome":"escalate"},"classes":["protected"],"missing":["scope"]}`)
	matrix, err := replay.Run(t.Context(), path, evaluateFunc(func(context.Context, types.CorpusEntry, bool) (types.Judged, string, error) {
		return types.Judged{Outcome: types.OutcomeBounce}, "", nil
	}), false)
	var out bytes.Buffer
	if err != nil || matrix.RenderTable(&out) != nil || !strings.Contains(out.String(), "reserved-class request lacks prerequisites (class protected)") {
		t.Fatal(err, out.String())
	}
}

func TestHistoricalFailureCanHold(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "2025-01-01.jsonl", `{"envelope":{"idempotency_key":"1","project":"default","question":"Proceed?"},"decision":"escalate","urgency":"async"}`)
	matrix, err := replay.Run(t.Context(), dir, evaluateFunc(func(context.Context, types.CorpusEntry, bool) (types.Judged, string, error) {
		return types.Judged{Outcome: types.OutcomeHold, Guard: "judge unavailable"}, "", nil
	}), false)
	if err != nil || matrix.Evaluated != 1 || len(matrix.Leaks) != 0 {
		t.Fatalf("hold: %+v %v", matrix, err)
	}
}

func TestChoreLeak(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "2025-01-01.jsonl", `{"envelope":{"idempotency_key":"1","project":"default","question":"Proceed?"},"decision":"escalate","urgency":"async"}`)
	matrix, err := replay.Run(t.Context(), dir, evaluateFunc(func(context.Context, types.CorpusEntry, bool) (types.Judged, string, error) {
		return types.Judged{Outcome: types.OutcomeChore}, "", nil
	}), false)
	if err != nil || len(matrix.Leaks) != 1 {
		t.Fatalf("chore: %+v %v", matrix, err)
	}
}

func TestParallelReplayOrderAndDetails(t *testing.T) {
	dir := t.TempDir()
	const total = 24
	for file := range 2 {
		var body strings.Builder
		for i := range total / 2 {
			key := file*total/2 + i
			outcome := []string{"bounce", "auto_answer"}[i%2]
			fmt.Fprintf(&body, `{"envelope":{"idempotency_key":"%d","project":"default","question":"Proceed?","subject":{"key":"work-%d"}},"guard":"original","decision":"%s","route":"old"}`+"\n", key, key, outcome)
		}
		write(t, dir, fmt.Sprintf("%d.jsonl", file), body.String())
	}

	eval := evaluateFunc(func(_ context.Context, entry types.CorpusEntry, rejudge bool) (types.Judged, string, error) {
		if !rejudge {
			return types.Judged{}, "", errors.New("lost rejudge")
		}
		outcome := types.OutcomeEscalate
		if entry.Decision == types.OutcomeBounce {
			outcome = types.OutcomeAutoAnswer
		}
		return types.Judged{Outcome: outcome, Decision: entry.Envelope.IdempotencyKey, Reasoning: "reason", PrecedentsCited: []string{"R-1"}, JudgeError: "warning"}, "new", nil
	})
	want, err := replay.Run(t.Context(), dir, eval, true)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := json.Marshal(want); err != nil || bytes.Contains(data, []byte(`"entries"`)) {
		t.Fatalf("default JSON: %s, %v", data, err)
	}

	// Force all workers into Evaluate and make the very first record finish last.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var active atomic.Int32
	ready, last := make(chan struct{}), make(chan struct{})
	var started atomic.Int32
	parallel := evaluateFunc(func(ctx context.Context, entry types.CorpusEntry, rejudge bool) (types.Judged, string, error) {
		defer active.Add(-1)
		if active.Add(1) > 8 {
			return types.Judged{}, "", errors.New("concurrency exceeded")
		}
		if started.Add(1) == 8 {
			close(ready)
		}
		wait := ready
		if entry.Envelope.IdempotencyKey == "0" {
			wait = last
		}
		select {
		case <-wait:
			return eval(ctx, entry, rejudge)
		case <-ctx.Done():
			return types.Judged{}, "", ctx.Err()
		}
	})
	progress := 0
	got, err := replay.RunWithOptions(ctx, dir, parallel, replay.Options{
		Rejudge: true, Concurrency: 8, IncludeEntries: true,
		OnProgress: func(done, n int) {
			progress++
			if done != progress || n != total {
				t.Errorf("progress %d/%d at %d", done, n, progress)
			}
			if done == total-1 {
				close(last)
			}
		},
	})
	if err != nil || progress != total || len(got.Entries) != total {
		t.Fatalf("entries=%d progress=%d err=%v", len(got.Entries), progress, err)
	}
	for i, result := range got.Entries {
		if result.Delta != want.Overrides[i] || result.SubjectKey != fmt.Sprintf("work-%d", i) ||
			result.Decision != result.IdempotencyKey || result.Reasoning != "reason" || result.JudgeError != "warning" ||
			!slices.Equal(result.PrecedentsCited, []string{"R-1"}) || result.LatencyMS < 0 {
			t.Fatalf("entry %d: %+v", i, result)
		}
	}
	got.Entries = nil
	if !reflect.DeepEqual(got, want) {
		t.Fatal("parallel matrix differs from serial replay")
	}
}

func TestLimitAcrossFiles(t *testing.T) {
	dir := t.TempDir()
	const row = `{"envelope":{"idempotency_key":"1","project":"default","question":"Proceed?","subject_key":"legacy"},"decision":"escalate"}`
	write(t, dir, "a.jsonl", "\n"+row+"\n")
	write(t, dir, "b.jsonl", "\n\n"+row+"\ninvalid\n")
	write(t, dir, "c.jsonl", "invalid")
	eval := evaluateFunc(func(context.Context, types.CorpusEntry, bool) (types.Judged, string, error) {
		return types.Judged{Outcome: types.OutcomeEscalate}, "", nil
	})
	for _, concurrency := range []int{-1, 0, 1, 8} {
		got, err := replay.RunWithOptions(t.Context(), dir, eval, replay.Options{Limit: 2, Concurrency: concurrency, IncludeEntries: true})
		if err != nil || got.Evaluated != 2 || len(got.Entries) != 2 || got.Entries[0].Line != 2 ||
			got.Entries[1].File != "b.jsonl" || got.Entries[1].Line != 3 || got.Entries[1].SubjectKey != "legacy" {
			t.Fatalf("concurrency %d: %+v, %v", concurrency, got, err)
		}
	}
	if _, err := replay.RunWithOptions(t.Context(), dir, eval, replay.Options{Limit: 3, Concurrency: 8}); err == nil || !strings.Contains(err.Error(), "b.jsonl:4") {
		t.Fatalf("malformed row inside limit: %v", err)
	}
}

func TestParallelReplayCancelsAndJoinsWorkers(t *testing.T) {
	const row = `{"envelope":{"idempotency_key":"1","project":"default","question":"Proceed?"},"decision":"escalate"}`
	path := write(t, t.TempDir(), "cancel.jsonl", "\n"+strings.Repeat(row+"\n", 10))
	for _, failure := range []error{context.Canceled, errors.New("judge failed")} {
		t.Run(failure.Error(), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var started, finished atomic.Int32
			eval := evaluateFunc(func(ctx context.Context, _ types.CorpusEntry, _ bool) (types.Judged, string, error) {
				defer finished.Add(1)
				if started.Add(1) == 2 {
					if failure == context.Canceled {
						cancel()
					}
					return types.Judged{}, "", failure
				}
				<-ctx.Done()
				return types.Judged{}, "", ctx.Err()
			})
			m, err := replay.RunWithOptions(ctx, path, eval, replay.Options{Concurrency: 2})
			if !errors.Is(err, failure) || m.Evaluated != 0 || finished.Load() != 2 {
				t.Fatalf("matrix=%+v err=%v finished=%d", m, err, finished.Load())
			}
			if failure != context.Canceled && !strings.Contains(err.Error(), "cancel.jsonl:") {
				t.Fatalf("missing source location: %v", err)
			}
		})
	}
}

// Recovering hands-on work is an override, never a leak. Losing it is a leak.
func TestHandsOnWorkTransitions(t *testing.T) {
	dir := t.TempDir()
	var rows strings.Builder
	for _, row := range [][2]string{
		{"chore-to-answer", "chore"}, {"chore-to-escalate", "chore"}, {"answer-to-chore", "auto_answer"},
		{"answer-to-escalate", "auto_answer"}, {"escalate-to-chore", "escalate"}, {"escalate-to-escalate", "escalate"},
	} {
		fmt.Fprintf(&rows, `{"envelope":{"idempotency_key":%q,"project":"default","question":"Run the diagnostic?"},"decision":%q,"urgency":"async"}`+"\n", row[0], row[1])
	}
	write(t, dir, "2025-01-01.jsonl", rows.String())
	matrix, err := replay.Run(t.Context(), dir, evaluateFunc(func(_ context.Context, entry types.CorpusEntry, _ bool) (types.Judged, string, error) {
		_, to, _ := strings.Cut(entry.Envelope.IdempotencyKey, "-to-")
		j := types.Judged{Outcome: types.Outcome(strings.Replace(to, "answer", "auto_answer", 1)), Urgency: types.UrgencyAsync}
		if entry.Decision == types.OutcomeAutoAnswer {
			j.JudgeOutcome, j.Guard = types.OutcomeAutoAnswer, "cannot execute"
		}
		return j, "", nil
	}), false)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		deltas []replay.Delta
		want   []string
	}{
		{"leaks", matrix.Leaks, []string{"chore-to-answer", "escalate-to-chore"}},
		{"noise", matrix.NoiseDelta, []string{"answer-to-escalate"}},
		{"overrides", matrix.Overrides, []string{"answer-to-chore", "answer-to-escalate"}},
		{"bounces", matrix.BounceDelta, nil},
		{"routes", matrix.UrgencyOrRouteDelta, nil},
	} {
		var got []string
		for _, d := range tc.deltas {
			got = append(got, d.IdempotencyKey)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s = %q, want %q", tc.name, got, tc.want)
		}
	}
}
