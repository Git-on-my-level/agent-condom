package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/replay"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func (c command) eval(ctx context.Context, args []string) (int, error) {
	flags := c.flags("eval")
	file := flags.String("file", "-", "envelope JSON file, or - for stdin")
	noJudge := flags.Bool("no-judge", false, "skip external judge runners")
	rawFile := flags.String("judge-raw", "", "recorded raw judge output file")
	if err := parse(flags, args, 0, 0, "eval --file FILE [--no-judge] [--judge-raw FILE]"); err != nil {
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

func (c command) replay(ctx context.Context, args []string) (int, error) {
	flags := c.flags("replay")
	corpus := flags.String("corpus", "", "JSONL file or corpus directory")
	candidate := flags.String("config", c.ConfigPath, "candidate policy config")
	rejudge := flags.Bool("rejudge", false, "run the candidate's judge chain")
	fail := flags.Bool("fail-on-leak", false, "exit 2 when a leak is detected")
	asJSON := flags.Bool("json", false, "write JSON")
	if err := parse(flags, args, 0, 0, "replay --corpus PATH --config FILE [--rejudge] [--fail-on-leak] [--json]"); err != nil {
		return 2, err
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
	matrix, err := replay.Run(ctx, *corpus, evaluator, *rejudge)
	if err != nil {
		return 0, err
	}
	if *asJSON {
		err = matrix.RenderJSON(c.Out)
	} else {
		err = matrix.RenderTable(c.Out)
	}
	if err != nil {
		return 0, err
	}
	if *fail && len(matrix.Leaks) > 0 {
		return 2, nil
	}
	return 0, nil
}
