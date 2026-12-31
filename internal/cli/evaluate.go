package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/replay"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func (c *command) eval(ctx context.Context, args []string) (int, error) {
	flags := c.flags("eval")
	file := flags.String("file", "", "envelope JSON file, or - for stdin")
	noJudge := flags.Bool("no-judge", false, "skip external judge runners")
	rawFile := flags.String("judge-raw", "", "recorded raw judge output file")
	if err := c.parse(flags, args, 0, 0); err != nil {
		return 2, err
	}
	var options EvalOptions
	options.NoJudge = *noJudge || *rawFile != ""
	if *rawFile != "" {
		raw, err := os.ReadFile(*rawFile)
		if err != nil {
			return 2, err
		}
		raw = bytes.TrimSpace(raw)
		if !json.Valid(raw) || raw[0] != '{' {
			return 2, errors.New("--judge-raw must contain one JSON object")
		}
		options.JudgeRaw = raw
	}
	var envelope types.Envelope
	err := c.input(*file, func(input io.Reader) error {
		var err error
		envelope, err = types.DecodeEnvelope(input)
		return err
	})
	if err != nil {
		return 2, err
	}
	if c.Runtime == nil {
		return 0, errors.New("evaluation backend is unavailable")
	}
	cfg, err := config.LoadConfig(c.ConfigPath)
	if err != nil {
		return 0, err
	}
	result, err := c.Runtime.Eval(ctx, cfg, envelope, options)
	if err != nil {
		return 0, err
	}
	return 0, c.json(result)
}

func (c *command) replay(ctx context.Context, args []string) (int, error) {
	flags := c.flags("replay")
	corpus := flags.String("corpus", "", "JSONL file or corpus directory")
	candidate := flags.String("config", c.ConfigPath, "candidate policy config")
	var opts replay.Options
	flags.BoolVar(&opts.Rejudge, "rejudge", false, "run the candidate's judge chain")
	flags.IntVar(&opts.Concurrency, "concurrency", 1, "maximum simultaneous evaluations")
	flags.IntVar(&opts.Limit, "limit", 0, "maximum entries across all files (0 for all)")
	flags.BoolVar(&opts.IncludeEntries, "include-entries", false, "include per-entry details in JSON")
	fail := flags.Bool("fail-on-leak", false, "exit 2 when a leak is detected")
	if err := c.parse(flags, args, 0, 0); err != nil {
		return 2, err
	}
	if opts.Concurrency < 1 {
		return 2, errors.New("--concurrency must be at least 1")
	}
	if opts.Limit < 0 {
		return 2, errors.New("--limit must be nonnegative")
	}
	if *corpus == "" {
		node, err := config.LoadNode(c.NodePath)
		if err != nil {
			return 0, err
		}
		*corpus = node.CorpusDir
		if *corpus == "" {
			return 2, errors.New("replay requires --corpus or a configured corpus_dir")
		}
	}
	if c.Runtime == nil {
		return 0, errors.New("replay backend is unavailable")
	}
	cfg, err := config.LoadConfig(*candidate)
	if err != nil {
		return 0, err
	}
	evaluator, err := c.Runtime.ReplayEvaluator(ctx, cfg)
	if err != nil {
		return 0, err
	}
	if opts.Rejudge && c.Err != nil {
		opts.OnProgress = func(done, total int) {
			if done%5 == 0 || done == total {
				fmt.Fprintf(c.Err, "replay: %d/%d\n", done, total)
			}
		}
	}
	matrix, err := replay.RunWithOptions(ctx, *corpus, evaluator, opts)
	if err != nil {
		return 0, err
	}
	if c.format == "text" {
		err = matrix.RenderTable(c.Out)
	} else {
		err = c.json(matrix)
	}
	if err != nil {
		return 0, err
	}
	if *fail && len(matrix.Leaks) > 0 {
		return 2, nil
	}
	return 0, nil
}
