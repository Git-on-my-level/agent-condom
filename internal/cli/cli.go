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
	"github.com/Git-on-my-level/agent-condom/internal/update"
)

const unreachableGuidance = "acdm node unreachable. Proceed only with a reversible default. If no reversible default is available, hold until the node returns."

type Client interface {
	mcp.Client
	WithdrawWithReason(context.Context, string, string) error
	Reply(context.Context, string, api.ReplyRequest) error
	Decide(context.Context, api.DecideRequest) (api.DecideResult, error)
	ListRules(context.Context) ([]types.Precedent, error)
	AddRule(context.Context, api.AddRuleRequest) (types.Precedent, error)
	ExpireRule(context.Context, string) error
	Report(context.Context, string) (api.Report, error)
	Status(context.Context) (types.PeerStatus, error)
	SetMode(context.Context, string, string) error
	RetryCallback(context.Context, string) error
	DropCallback(context.Context, string) error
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
	code, err := c.run(ctx, args)
	if errors.Is(err, flag.ErrHelp) {
		text, _ := topicHelp(c.topic)
		fmt.Fprint(c.Out, text)
		return 0
	}
	if err != nil {
		if code == 0 {
			code = 1
		}
		c.fail(code, err)
	}
	return code
}

type command struct {
	Deps
	topic  string // Command path, for help and error reports.
	format string // "json", "text", or empty for the command's default.
	url    string // --url value.
	// tokenEnv names the intake token variable. Only commands that the HTTP
	// intake listener serves set it.
	tokenEnv string
}

func (c *command) run(ctx context.Context, args []string) (int, error) {
	args, err := c.leading(args)
	if err != nil {
		return 2, err
	}
	name, args := args[0], args[1:]
	if name == "help" {
		return c.help(args)
	}
	if _, ok := leafHelp[name]; !ok {
		return 2, fmt.Errorf("unknown command %q", name)
	}
	c.topic = name
	if name != "version" && name != "update" && name != "mine" {
		if m, err := update.New(c.Version); err == nil {
			stderr, _ := c.Err.(*os.File)
			if notice := m.Schedule(name, args, stderr); notice != "" {
				c.warn(notice)
			}
		}
	}
	switch name {
	case "update":
		return c.update(ctx, args)
	case "version":
		if err := c.parse(c.flags(name), args, 0, 0); err != nil {
			return 2, err
		}
		return 0, c.confirm(map[string]string{"version": c.Version}, "acdm "+c.Version)
	case "ask", "submit", "await":
		return c.escalation(ctx, name, args)
	case "resolve":
		return c.resolve(ctx, args)
	case "reply", "withdraw", "mode", "callback":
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
	case "mine":
		return c.mine(ctx, args)
	case "status":
		return c.status(ctx, args)
	case "init":
		return c.init(args)
	case "inbox":
		return c.inbox(ctx, args)
	case "service":
		return c.service(ctx, args)
	default:
		return c.mcp(ctx, args)
	}
}

// leading consumes output flags before the command name. No command, -h and
// --help ask for the root help; --version is an alias for version.
func (c *command) leading(args []string) ([]string, error) {
	flags := c.flags("")
	version := flags.Bool("version", false, "")
	if err := flags.Parse(args); err != nil {
		return nil, usageError(err)
	}
	if *version {
		return append([]string{"version"}, flags.Args()...), nil
	}
	if flags.NArg() == 0 {
		return nil, flag.ErrHelp
	}
	return flags.Args(), nil
}

// subcommand splits off the action of a command group, after any output flags.
func (c *command) subcommand(args []string) (string, []string, error) {
	flags := c.flags(c.topic)
	if err := flags.Parse(args); err != nil {
		return "", nil, usageError(err)
	}
	if flags.NArg() == 0 || flags.Arg(0) == "help" {
		return "", nil, flag.ErrHelp
	}
	return flags.Arg(0), flags.Args()[1:], nil
}

func (c *command) mcp(ctx context.Context, args []string) (int, error) {
	// Accept output flags before "config" or "serve" (like rule and service)
	// while keeping bare `acdm mcp [--url ...]` on the nodeFlags path.
	probe := command{Deps: c.Deps, topic: c.topic, format: c.format}
	if flags := probe.flags("mcp"); flags.Parse(args) == nil && flags.NArg() > 0 {
		switch flags.Arg(0) {
		case "config":
			c.format = probe.format
			return c.mcpConfig(flags.Args()[1:])
		case "serve":
			c.format = probe.format
			return c.mcpServe(ctx, flags.Args()[1:])
		case "help":
			c.format = probe.format
			if flags.NArg() > 1 {
				return c.help(append([]string{"mcp"}, flags.Args()[1:]...))
			}
			return 0, flag.ErrHelp
		}
	}
	if err := c.parse(c.nodeFlags("mcp"), args, 0, 0); err != nil {
		return 2, err
	}
	client, err := c.client()
	if err != nil {
		return 0, err
	}
	return 0, mcp.Serve(ctx, c.In, c.Out, client, c.Version)
}

// nodeURL is the node address given by --url or ACDM_URL, if any.
func (c *command) nodeURL() string {
	if c.url != "" {
		return c.url
	}
	return os.Getenv("ACDM_URL")
}

const defaultTokenEnv = "ACDM_TOKEN"

// urlClient uses the HTTP intake listener when a token is set, and otherwise
// the node API, which has no login of its own.
func (c *command) urlClient(address string) (*api.Client, error) {
	if c.tokenEnv != "" {
		token := strings.TrimSpace(os.Getenv(c.tokenEnv))
		if token != "" {
			return api.NewIntakeClient(address, token)
		}
		if c.tokenEnv != defaultTokenEnv {
			return nil, fmt.Errorf("no intake token in $%s", c.tokenEnv)
		}
	}
	return api.NewURLClient(address)
}

func (c *command) client() (Client, error) {
	if c.Client != nil {
		return c.Client, nil
	}
	if address := c.nodeURL(); address != "" {
		client, err := c.urlClient(address)
		if err != nil {
			return nil, failure{error: err, code: "config", next: "acdm help " + c.topic}
		}
		return client, nil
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

func (c *command) configs() (*config.NodeConfig, *config.Config, error) {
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

// flags starts a command's flag set and makes it the topic of help and errors.
func (c *command) flags(topic string) *flag.FlagSet {
	c.topic = topic
	flags := flag.NewFlagSet(topic, flag.ContinueOnError)
	flags.SetOutput(io.Discard) // Run reports help and errors.
	c.outputFlags(flags)
	return flags
}

// nodeFlags is flags for a command that calls a node.
func (c *command) nodeFlags(topic string) *flag.FlagSet {
	flags := c.flags(topic)
	flags.StringVar(&c.url, "url", "", "node URL")
	return flags
}

// askFlags is nodeFlags for a command the HTTP intake listener also serves.
func (c *command) askFlags(topic string) *flag.FlagSet {
	flags := c.nodeFlags(topic)
	flags.StringVar(&c.tokenEnv, "token-env", defaultTokenEnv, "variable holding the HTTP intake token")
	return flags
}

func usageError(err error) error {
	if name, ok := strings.CutPrefix(err.Error(), "flag provided but not defined: -"); ok {
		return fmt.Errorf("unknown flag --%s", name)
	}
	return err
}

// parse keeps positional IDs in order while allowing flags after them.
func (c *command) parse(flags *flag.FlagSet, args []string, minArgs, maxArgs int) error {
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
		// The "--" added below must not become the value.
		if i+1 == len(args) || args[i+1] == "--" {
			return fmt.Errorf("flag --%s needs a value", name)
		}
		i++
		options = append(options, args[i])
	}
	if err := flags.Parse(append(append(options, "--"), positional...)); err != nil {
		return usageError(err)
	}
	// Checked here because flag errors repeat the value, which may hold a secret.
	if c.url != "" {
		if _, err := c.urlClient(c.url); err != nil {
			return err
		}
	}
	if flags.NArg() < minArgs || flags.NArg() > maxArgs {
		return errors.New("usage: " + usageLine(c.topic))
	}
	return nil
}

func (c *command) input(path string, read func(io.Reader) error) error {
	if path == "" || path == "-" {
		if file, ok := c.In.(*os.File); ok && path == "" {
			if info, err := file.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
				return errors.New("no envelope: give --file FILE, or --file - for stdin")
			}
		}
		return read(c.In)
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	return read(file)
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
