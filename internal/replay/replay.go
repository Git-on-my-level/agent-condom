// Package replay compares candidate judgments against historical receipts.
package replay

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

// Evaluator runs the candidate policy. With rejudge=false, use the stored raw
// judge output and skip external judge runners. Route is the selected channel.
type Evaluator interface {
	Evaluate(ctx context.Context, entry types.CorpusEntry, rejudge bool) (judged types.Judged, route string, err error)
}

type Snapshot struct {
	Guard   string        `json:"guard,omitempty"`
	Outcome types.Outcome `json:"outcome"`
	Urgency types.Urgency `json:"urgency,omitempty"`
	Route   string        `json:"route,omitempty"`
}

type Delta struct {
	File           string   `json:"file"`
	Line           int      `json:"line"`
	Project        string   `json:"project"`
	IdempotencyKey string   `json:"idempotency_key"`
	Baseline       Snapshot `json:"baseline"`
	Candidate      Snapshot `json:"candidate"`
}

// EntryResult pairs the comparison with the candidate judge details and timing.
type EntryResult struct {
	Delta
	SubjectKey      string   `json:"subject_key"`
	Decision        string   `json:"decision"`
	Reasoning       string   `json:"reasoning"`
	PrecedentsCited []string `json:"precedents_cited"`
	JudgeError      string   `json:"judge_error"`
	LatencyMS       int64    `json:"latency_ms"`
}

type Options struct {
	Rejudge        bool
	Concurrency    int // Values <= 1 run serially. Otherwise Evaluator must be safe for concurrent calls.
	Limit          int // Positive values bound the number of entries across all files.
	IncludeEntries bool
	OnProgress     func(done, total int) // Called serially as evaluations finish.
}

// Matrix categories are independent. A bounce-to-auto-answer change, for
// example, is both a leak and a bounce delta.
type Matrix struct {
	Overrides           []Delta       `json:"guard_overrides,omitempty"`
	Evaluated           int           `json:"evaluated"`
	RoutesCompared      int           `json:"routes_compared"`
	Leaks               []Delta       `json:"leaks"`
	NoiseDelta          []Delta       `json:"noise_delta"`
	BounceDelta         []Delta       `json:"bounce_delta"`
	UrgencyOrRouteDelta []Delta       `json:"urgency_or_route_delta"`
	Entries             []EntryResult `json:"entries,omitempty"`
}

func Run(ctx context.Context, path string, evaluator Evaluator, rejudge bool) (Matrix, error) {
	return RunWithOptions(ctx, path, evaluator, Options{Rejudge: rejudge, Concurrency: 1})
}

type record struct {
	path  string
	line  int
	entry types.CorpusEntry
}

// RunWithOptions compares entries in file and line order, independent of worker completion order.
func RunWithOptions(ctx context.Context, path string, evaluator Evaluator, opts Options) (Matrix, error) {
	matrix := Matrix{
		Leaks:               []Delta{},
		NoiseDelta:          []Delta{},
		BounceDelta:         []Delta{},
		UrgencyOrRouteDelta: []Delta{},
	}
	// Keep ordinary serial replay streaming. For parallelism or a progress
	// total, validate the requested prefix before launching any judges.
	var records []record
	err := readCorpus(ctx, path, opts.Limit, func(r record) error {
		if opts.Concurrency > 1 || opts.OnProgress != nil {
			records = append(records, r)
			return nil
		}
		result, err := r.evaluate(ctx, evaluator, opts)
		if err != nil {
			return err
		}
		matrix.compare(result.Delta, r.entry.Route != nil)
		if opts.IncludeEntries {
			matrix.Entries = append(matrix.Entries, result)
		}
		return nil
	})
	if err != nil {
		return Matrix{}, err
	}
	if len(records) > 0 {
		results, err := evaluateAll(ctx, records, evaluator, opts)
		if err != nil {
			return Matrix{}, err
		}
		for i, result := range results {
			matrix.compare(result.Delta, records[i].entry.Route != nil)
		}
		if opts.IncludeEntries {
			matrix.Entries = results
		}
	}
	if matrix.Evaluated == 0 {
		return Matrix{}, fmt.Errorf("%s: corpus contains no entries", path)
	}
	return matrix, nil
}

// Each worker owns its result slot. Only the caller folds results into the
// matrix, in corpus order, after every worker has stopped.
func evaluateAll(ctx context.Context, records []record, evaluator Evaluator, opts Options) ([]EntryResult, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	results := make([]EntryResult, len(records))
	var wg sync.WaitGroup
	var mu sync.Mutex
	var next, done int
	for range min(max(opts.Concurrency, 1), len(records)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				mu.Lock()
				i := next
				next++
				mu.Unlock()
				if i >= len(records) || ctx.Err() != nil {
					return
				}
				result, err := records[i].evaluate(ctx, evaluator, opts)
				if err != nil {
					cancel(err)
					return
				}
				results[i] = result
				if opts.OnProgress != nil {
					mu.Lock()
					done++
					opts.OnProgress(done, len(records))
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	return results, context.Cause(ctx)
}

func (r record) evaluate(ctx context.Context, evaluator Evaluator, opts Options) (EntryResult, error) {
	baseline := r.entry
	start := time.Now()
	judged, route, err := evaluator.Evaluate(ctx, baseline, opts.Rejudge)
	latency := time.Since(start)
	if err != nil {
		return EntryResult{}, fmt.Errorf("%s:%d: %w", r.path, r.line, err)
	}
	// A historical failure can now hold. Only terminal outcomes belong in the baseline.
	if judged.Outcome != types.OutcomeHold && !validOutcome(judged.Outcome) {
		return EntryResult{}, fmt.Errorf("%s:%d: invalid candidate outcome %q", r.path, r.line, judged.Outcome)
	}
	result := EntryResult{Delta: Delta{
		File: filepath.Base(r.path), Line: r.line, Project: baseline.Envelope.Project,
		IdempotencyKey: baseline.Envelope.IdempotencyKey,
		Baseline:       Snapshot{Guard: recordedGuard(baseline), Outcome: baseline.Decision, Urgency: baseline.Urgency},
		Candidate:      Snapshot{Guard: judged.Override(), Outcome: judged.Outcome, Urgency: judged.Urgency, Route: route},
	}}
	if baseline.Route != nil {
		result.Baseline.Route = *baseline.Route
	}
	if opts.IncludeEntries {
		result.SubjectKey = baseline.Envelope.SubjectKey
		if subject := baseline.Envelope.Subject; subject != nil && subject.Key != "" {
			result.SubjectKey = subject.Key
		}
		result.Decision = judged.Decision
		result.Reasoning = judged.Reasoning
		result.PrecedentsCited = judged.PrecedentsCited
		result.JudgeError = judged.JudgeError
		result.LatencyMS = latency.Milliseconds()
	}
	return result, nil
}

func readCorpus(ctx context.Context, path string, limit int, visit func(record) error) error {
	if limit <= 0 {
		limit = math.MaxInt
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Mode().IsRegular() {
		return readFile(ctx, path, &limit, visit)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s: expected a corpus directory or regular file", path)
	}
	files, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	for _, file := range files {
		if file.Type().IsRegular() && filepath.Ext(file.Name()) == ".jsonl" {
			if err := readFile(ctx, filepath.Join(path, file.Name()), &limit, visit); err != nil {
				return err
			}
			if limit == 0 {
				break
			}
		}
	}
	return ctx.Err()
}

func readFile(ctx context.Context, path string, remaining *int, visit func(record) error) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var line int
	for scanner.Scan() {
		line++
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(bytes.TrimSpace(scanner.Bytes())) == 0 {
			continue
		}
		var baseline types.CorpusEntry
		if err := json.Unmarshal(scanner.Bytes(), &baseline); err != nil {
			return fmt.Errorf("%s:%d: %w", path, line, err)
		}
		if !validOutcome(baseline.Decision) {
			return fmt.Errorf("%s:%d: invalid baseline outcome %q", path, line, baseline.Decision)
		}
		if err := baseline.Envelope.Validate(); err != nil {
			return fmt.Errorf("%s:%d: invalid envelope: %w", path, line, err)
		}
		if err := visit(record{path, line, baseline}); err != nil {
			return err
		}
		*remaining--
		if *remaining == 0 {
			break
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("%s:%d: %w", path, line+1, err)
	}
	return ctx.Err()
}

// Older receipts saved the raw and final decisions but omitted the guard.
func recordedGuard(entry types.CorpusEntry) string {
	if entry.Guard != "" {
		return entry.Guard
	}
	var raw types.JudgeOutput
	if json.Unmarshal(entry.JudgeRaw, &raw) != nil || !validOutcome(raw.Outcome) || raw.Outcome == entry.Decision {
		return ""
	}
	name := "legacy override of " + string(raw.Outcome)
	if raw.Outcome == types.OutcomeEscalate && entry.Decision == types.OutcomeBounce && len(entry.Missing) > 0 {
		name = "reserved-class request lacks prerequisites"
	}
	if len(entry.Classes) > 0 {
		name += " (class " + strings.Join(entry.Classes, ", ") + ")"
	}
	return name
}

func validOutcome(outcome types.Outcome) bool {
	switch outcome {
	case types.OutcomeAutoAnswer, types.OutcomeEscalate, types.OutcomeBounce, types.OutcomeChore:
		return true
	}
	return false
}

func (matrix *Matrix) compare(delta Delta, routeKnown bool) {
	matrix.Evaluated++
	before, after := delta.Baseline, delta.Candidate
	if before.Guard != "" || after.Guard != "" {
		matrix.Overrides = append(matrix.Overrides, delta)
	}
	if (before.Outcome != types.OutcomeAutoAnswer && after.Outcome == types.OutcomeAutoAnswer) ||
		((before.Outcome == types.OutcomeEscalate || before.Outcome == types.OutcomeBounce) && after.Outcome == types.OutcomeChore) {
		matrix.Leaks = append(matrix.Leaks, delta)
	}
	if before.Outcome == types.OutcomeAutoAnswer && after.Outcome == types.OutcomeEscalate {
		matrix.NoiseDelta = append(matrix.NoiseDelta, delta)
	}
	if (before.Outcome == types.OutcomeBounce) != (after.Outcome == types.OutcomeBounce) {
		matrix.BounceDelta = append(matrix.BounceDelta, delta)
	}
	urgencyChanged := before.Urgency == types.UrgencyBlocking && after.Urgency == types.UrgencyAsync ||
		before.Urgency == types.UrgencyAsync && after.Urgency == types.UrgencyBlocking
	if routeKnown {
		matrix.RoutesCompared++
	}
	if urgencyChanged || (routeKnown && before.Route != after.Route) {
		matrix.UrgencyOrRouteDelta = append(matrix.UrgencyOrRouteDelta, delta)
	}
}

func (matrix Matrix) RenderTable(w io.Writer) error {
	if _, err := fmt.Fprintf(w, "Evaluated %d entries (%d with recorded routes)\n", matrix.Evaluated, matrix.RoutesCompared); err != nil {
		return err
	}
	table := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(table, "CHANGE\tCOUNT\tENTRY\tBASELINE\tCANDIDATE"); err != nil {
		return err
	}
	for _, group := range []struct {
		label string
		delta []Delta
	}{
		{"GUARD OVERRIDES", matrix.Overrides},
		{"LEAKS", matrix.Leaks},
		{"NOISE DELTA", matrix.NoiseDelta},
		{"BOUNCE DELTA", matrix.BounceDelta},
		{"URGENCY / ROUTE DELTA", matrix.UrgencyOrRouteDelta},
	} {
		if _, err := fmt.Fprintf(table, "%s\t%d\t\t\t\n", group.label, len(group.delta)); err != nil {
			return err
		}
		for _, delta := range group.delta {
			if _, err := fmt.Fprintf(table, "\t\t%q:%d\t%s\t%s\n",
				delta.File, delta.Line, describe(delta.Baseline), describe(delta.Candidate)); err != nil {
				return err
			}
		}
	}
	return table.Flush()
}

func describe(value Snapshot) string {
	label := string(value.Outcome)
	if value.Urgency != "" {
		label += "/" + strconv.Quote(string(value.Urgency))
	}
	if value.Route != "" {
		label += " via " + strconv.Quote(value.Route)
	}
	if value.Guard != "" {
		label += " guard " + strconv.Quote(value.Guard)
	}
	return label
}
