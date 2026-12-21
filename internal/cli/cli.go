// Package cli contains the acdm command router. The executable supplies the
// owning runtime and may rely on the default loopback HTTP client.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/api"
	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/mcp"
	"github.com/Git-on-my-level/agent-condom/internal/replay"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const usage = `Usage: acdm <command> [options]
Commands: init, serve, doctor, ask, submit, await, inbox, resolve, withdraw,
          cannot-execute, rule, eval, replay, report, status, mode, callback, mcp, service,
          version

Config lives in $ACDM_HOME, else ./node.toml if present, else
$XDG_CONFIG_HOME/acdm (default ~/.config/acdm). Setup guide:
https://github.com/Git-on-my-level/agent-condom/blob/main/docs/onboarding.md
`

const unreachableGuidance = "Local acdm node unreachable. Proceed only with a reversible default. If no reversible default is available, hold until the node returns."

type Client interface {
	mcp.Client
	WithdrawWithReason(context.Context, string, string) error
	Decide(context.Context, api.DecideRequest) (api.DecideResult, error)
	ListRules(context.Context) ([]types.Precedent, error)
	AddRule(context.Context, api.AddRuleRequest) (types.Precedent, error)
	ExpireRule(context.Context, string) error
	Report(context.Context, string) (api.Report, error)
	Status(context.Context) (types.PeerStatus, error)
	SetMode(context.Context, string, string) error
	RetryCallback(context.Context, string) error
	DropCallback(context.Context, string) error
	CannotExecute(context.Context, string, string) (types.Escalation, error)
}

type Runtime interface {
	Serve(context.Context, *config.NodeConfig, *config.Config) error
	Eval(context.Context, *config.Config, types.Envelope, EvalOptions) (types.Judged, error)
	ReplayEvaluator(context.Context, *config.Config) (replay.Evaluator, error)
	FleetStatus(context.Context, *config.NodeConfig, *config.Config) ([]FleetNode, error)
	// Doctor checks runtime-owned dependencies, including template functions
	// and peer health. The router already loads and validates both configs.
	Doctor(context.Context, *config.NodeConfig, *config.Config) ([]Check, error)
}

type EvalOptions struct {
	NoJudge  bool
	JudgeRaw json.RawMessage
	// NoVerify skips verify_auto_answer, so replay measures the judge alone.
	NoVerify bool
}

type FleetNode struct {
	Status     types.PeerStatus  `json:"status"`
	Health     *types.PeerHealth `json:"health,omitempty"`
	ConfigSkew bool              `json:"config_skew"`
	Error      string            `json:"error,omitempty"`
}

type Check struct {
	Name   string
	Detail string
	OK     bool
	// Warn marks a check that is advisory: it prints "warn" and never fails
	// doctor.
	Warn bool
}

type Deps struct {
	In         io.Reader
	Out        io.Writer
	Err        io.Writer
	Version    string
	NodePath   string
	ConfigPath string
	Client     Client
	Runtime    Runtime
}

func Run(ctx context.Context, args []string, deps Deps) int {
	c := command{Deps: deps}
	if c.In == nil {
		c.In = os.Stdin
	}
	if c.Out == nil {
		c.Out = os.Stdout
	}
	if c.Err == nil {
		c.Err = os.Stderr
	}
	if c.Version == "" {
		c.Version = "dev"
	}
	if c.NodePath == "" || c.ConfigPath == "" {
		home := Home()
		if c.NodePath == "" {
			c.NodePath = filepath.Join(home, "node.toml")
		}
		if c.ConfigPath == "" {
			c.ConfigPath = filepath.Join(home, "config.toml")
		}
	}
	if len(args) == 0 {
		fmt.Fprint(c.Out, usage)
		return 0
	}
	code, err := c.run(ctx, args[0], args[1:])
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		if code == 0 {
			code = 1
		}
		fmt.Fprintln(c.Err, err)
	}
	return code
}

type command struct{ Deps }

func (c command) run(ctx context.Context, name string, args []string) (int, error) {
	switch name {
	case "help", "-h", "--help":
		fmt.Fprint(c.Out, usage)
	case "version", "-version", "--version":
		if len(args) != 0 {
			return 2, errors.New("usage: acdm version")
		}
		_, err := fmt.Fprintf(c.Out, "acdm %s\n", c.Version)
		return 0, err
	case "ask", "submit", "await":
		return c.escalation(ctx, name, args)
	case "resolve":
		return c.resolve(ctx, args)
	case "cannot-execute":
		return c.cannotExecute(ctx, args)
	case "withdraw", "mode", "callback":
		return c.action(ctx, name, args)
	case "rule":
		return c.rule(ctx, args)
	case "serve", "doctor":
		return c.nodeCommand(ctx, name, args)
	case "eval":
		return c.eval(ctx, args)
	case "replay":
		return c.replay(ctx, args)
	case "report":
		return c.report(ctx, args)
	case "status":
		return c.status(ctx, args)
	case "init":
		return c.init(args)
	case "inbox":
		return c.inbox(ctx, args)
	case "service":
		return c.service(ctx, args)
	case "mcp":
		if len(args) > 0 && args[0] == "config" {
			return c.mcpConfig(args[1:])
		}
		if len(args) > 0 && args[0] == "serve" {
			return c.mcpServe(ctx, args[1:])
		}
		if len(args) != 0 {
			return 2, errors.New("usage: acdm mcp | acdm mcp config [--client NAME] | acdm mcp serve --origin HTTPS_ORIGIN --token-file FILE")
		}
		client, err := c.client()
		if err != nil {
			return 0, err
		}
		return 0, mcp.Serve(ctx, c.In, c.Out, client, c.Version)
	default:
		return 2, fmt.Errorf("unknown command %q\n%s", name, usage)
	}
	return 0, nil
}

func (c command) client() (Client, error) {
	if c.Client != nil {
		return c.Client, nil
	}
	node, err := config.LoadNode(c.NodePath)
	if errors.Is(err, fs.ErrNotExist) {
		// Askers on a machine whose node config lives elsewhere still reach
		// the default loopback address.
		return api.NewClient(config.DefaultListenLocal)
	}
	if err != nil {
		return nil, err
	}
	return api.NewClient(node.ListenLocal)
}

// Home returns the directory holding node.toml and config.toml: $ACDM_HOME,
// else the working directory when it has node.toml, else
// $XDG_CONFIG_HOME/acdm or ~/.config/acdm.
func Home() string {
	if home := os.Getenv("ACDM_HOME"); home != "" {
		return home
	}
	if _, err := os.Stat("node.toml"); err == nil {
		return "."
	}
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "acdm")
	}
	if user, err := os.UserHomeDir(); err == nil {
		return filepath.Join(user, ".config", "acdm")
	}
	return "."
}

func (c command) configs() (*config.NodeConfig, *config.Config, error) {
	node, err := config.LoadNode(c.NodePath)
	if err != nil {
		return nil, nil, err
	}
	cfg, err := config.LoadConfig(c.ConfigPath)
	if err != nil {
		return nil, nil, err
	}
	if err := config.Validate(cfg, node.Name); err != nil {
		return nil, nil, err
	}
	return node, cfg, nil
}

func (c command) flags(name string) *flag.FlagSet {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(c.Err)
	return flags
}

// parse keeps positional IDs in order while allowing flags after them.
func parse(flags *flag.FlagSet, args []string, minArgs, maxArgs int, syntax string) error {
	var options, positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			positional = append(positional, arg)
			continue
		}
		options = append(options, arg)
		name, _, assigned := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		option := flags.Lookup(name)
		if option == nil || assigned {
			continue
		}
		boolean, ok := option.Value.(interface{ IsBoolFlag() bool })
		if ok && boolean.IsBoolFlag() {
			continue
		}
		if i+1 < len(args) {
			i++
			options = append(options, args[i])
		}
	}
	if err := flags.Parse(append(append(options, "--"), positional...)); err != nil {
		return err
	}
	if flags.NArg() < minArgs || flags.NArg() > maxArgs {
		return fmt.Errorf("usage: acdm %s", syntax)
	}
	return nil
}

func (c command) input(path string, read func(io.Reader) error) error {
	if path == "" || path == "-" {
		return read(c.In)
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	return read(file)
}

func (c command) json(value any) error {
	encoder := json.NewEncoder(c.Out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

type waitFlag struct{ time.Duration }

func (w *waitFlag) IsBoolFlag() bool { return true }

func (w *waitFlag) Set(value string) error {
	switch value {
	case "true":
		w.Duration = api.MaxWait
	case "false":
		w.Duration = 0
	default:
		duration, err := time.ParseDuration(value)
		if err != nil || duration < 0 {
			return fmt.Errorf("wait must be true, false, or a nonnegative duration")
		}
		w.Duration = duration
	}
	return nil
}
