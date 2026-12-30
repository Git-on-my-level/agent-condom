package replay_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
