// Package replay compares candidate judgments against historical receipts.
package replay

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"text/tabwriter"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

// Evaluator runs the candidate policy. With rejudge=false, use the stored raw
// judge output and skip external judge runners. Route is the selected channel.
type Evaluator interface {
	Evaluate(ctx context.Context, entry types.CorpusEntry, rejudge bool) (judged types.Judged, route string, err error)
}

type Snapshot struct {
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

// Matrix categories are independent. A bounce-to-auto-answer change, for
// example, is both a leak and a bounce delta.
type Matrix struct {
	Evaluated           int     `json:"evaluated"`
	RoutesCompared      int     `json:"routes_compared"`
	Leaks               []Delta `json:"leaks"`
	NoiseDelta          []Delta `json:"noise_delta"`
	BounceDelta         []Delta `json:"bounce_delta"`
	UrgencyOrRouteDelta []Delta `json:"urgency_or_route_delta"`
}

func Run(ctx context.Context, path string, evaluator Evaluator, rejudge bool) (Matrix, error) {
	matrix := Matrix{
		Leaks:               []Delta{},
		NoiseDelta:          []Delta{},
		BounceDelta:         []Delta{},
		UrgencyOrRouteDelta: []Delta{},
	}
	info, err := os.Stat(path)
	if err != nil {
		return Matrix{}, err
	}
	switch {
	case info.Mode().IsRegular():
		err = matrix.read(ctx, path, evaluator, rejudge)
		if err != nil {
			return Matrix{}, err
		}
	case info.IsDir():
		files, err := os.ReadDir(path)
		if err != nil {
			return Matrix{}, err
		}
		for _, file := range files {
			if file.Type().IsRegular() && filepath.Ext(file.Name()) == ".jsonl" {
				if err := matrix.read(ctx, filepath.Join(path, file.Name()), evaluator, rejudge); err != nil {
					return Matrix{}, err
				}
			}
		}
	default:
		return Matrix{}, fmt.Errorf("%s: expected a corpus directory or regular file", path)
	}
	if matrix.Evaluated == 0 {
		return Matrix{}, fmt.Errorf("%s: corpus contains no entries", path)
	}
	return matrix, nil
}

func (matrix *Matrix) read(ctx context.Context, path string, evaluator Evaluator, rejudge bool) error {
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
		// The shared corpus contract predates channel tracking. Existing
		// receipts still support outcome and urgency comparisons.
		var baseline struct {
			types.CorpusEntry
			Route *string `json:"route"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &baseline); err != nil {
			return fmt.Errorf("%s:%d: %w", path, line, err)
		}
		if !validOutcome(baseline.Decision) {
			return fmt.Errorf("%s:%d: invalid baseline outcome %q", path, line, baseline.Decision)
		}
		if err := baseline.Envelope.Validate(); err != nil {
			return fmt.Errorf("%s:%d: invalid envelope: %w", path, line, err)
		}
		judged, route, err := evaluator.Evaluate(ctx, baseline.CorpusEntry, rejudge)
		if err != nil {
			return fmt.Errorf("%s:%d: %w", path, line, err)
		}
		if !validOutcome(judged.Outcome) {
			return fmt.Errorf("%s:%d: invalid candidate outcome %q", path, line, judged.Outcome)
		}
		delta := Delta{
			File: filepath.Base(path), Line: line, Project: baseline.Envelope.Project,
			IdempotencyKey: baseline.Envelope.IdempotencyKey,
			Baseline:       Snapshot{Outcome: baseline.Decision, Urgency: baseline.Urgency},
			Candidate:      Snapshot{Outcome: judged.Outcome, Urgency: judged.Urgency, Route: route},
		}
		if baseline.Route != nil {
			delta.Baseline.Route = *baseline.Route
		}
		matrix.compare(delta, baseline.Route != nil)
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("%s:%d: %w", path, line+1, err)
	}
	return ctx.Err()
}

func validOutcome(outcome types.Outcome) bool {
	switch outcome {
	case types.OutcomeAutoAnswer, types.OutcomeEscalate, types.OutcomeBounce:
		return true
	}
	return false
}

func (matrix *Matrix) compare(delta Delta, routeKnown bool) {
	matrix.Evaluated++
	before, after := delta.Baseline, delta.Candidate
	if before.Outcome != types.OutcomeAutoAnswer && after.Outcome == types.OutcomeAutoAnswer {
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

func (matrix Matrix) RenderJSON(w io.Writer) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(matrix)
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
	return label
}
