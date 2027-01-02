// Package config defines the node-local and fleet-wide TOML contracts.
package config

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/BurntSushi/toml"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

const (
	DefaultListenLocal = "127.0.0.1:7465"
	DefaultDataDir     = "~/.local/state/acdm"
	ModeOff            = "off"
	ModeShadow         = "shadow"
	ModeLive           = "live"
)

// NodeConfig contains settings specific to the machine running acdm.
type NodeConfig struct {
	Name        string `toml:"name" json:"name"`
	DataDir     string `toml:"data_dir" json:"data_dir"`
	ListenLocal string `toml:"listen_local" json:"listen_local"`
	ListenPeer  string `toml:"listen_peer" json:"listen_peer,omitempty"`
	CorpusDir   string `toml:"corpus_dir" json:"corpus_dir,omitempty"`
	// IdentityDir defaults to the directory containing node.toml on load.
	IdentityDir string `toml:"-" json:"-"`
}

// Config is shared across nodes. Map keys are TOML table names, and ordered
// lists keep their declared order for judge fallback, routing, and hashing.
type Config struct {
	Version   int                           `toml:"version" json:"version"`
	Nodes     []Node                        `toml:"node" json:"nodes"`
	Judge     JudgeConfig                   `toml:"judge" json:"judge"`
	Alerts    AlertsConfig                  `toml:"alerts" json:"alerts"`
	Callbacks map[string]types.CallbackSpec `toml:"callback" json:"callbacks,omitempty"`
	Channels  map[string]ChannelConfig      `toml:"channel" json:"channels"`
	Classes   map[string]ClassConfig        `toml:"class" json:"classes"`
	Prereqs   map[string]PrereqConfig       `toml:"prereq" json:"prereqs"`
	Projects  map[string]ProjectConfig      `toml:"project" json:"projects"`
	// HTTPIntake stays out of ConfigHash: it changes how asks arrive, not how
	// they are decided, so nodes may differ without a skew alert.
	HTTPIntake HTTPIntakeConfig `toml:"http_intake" json:"-"`
}

// DefaultHTTPIntakeMaxBody is used when max_body_bytes is omitted.
const DefaultHTTPIntakeMaxBody = types.MaxIntakeBytes

// HTTPIntakeConfig opens an authenticated listener that lets other hosts submit
// and follow asks. It exposes no operator or answer routes. The token comes
// from exactly one of TokenEnv and TokenFile.
type HTTPIntakeConfig struct {
	Enabled      bool   `toml:"enabled"`
	Listen       string `toml:"listen"`
	TokenEnv     string `toml:"token_env"`
	TokenFile    string `toml:"token_file"`
	MaxBodyBytes int64  `toml:"max_body_bytes"`
}

// Token reads the bearer token. Errors never include its value.
func (h HTTPIntakeConfig) Token() (string, error) {
	var token string
	if h.TokenFile != "" {
		path, err := expandHome(h.TokenFile)
		if err != nil {
			return "", fmt.Errorf("http_intake.token_file: %w", err)
		}
		if token, err = ReadTokenFile(path); err != nil {
			return "", fmt.Errorf("http_intake.token_file: %w", err)
		}
	} else {
		token = strings.TrimSpace(os.Getenv(h.TokenEnv))
	}
	if token == "" {
		return "", fmt.Errorf("http_intake: no bearer token in %s", cmp.Or(h.TokenFile, "$"+h.TokenEnv))
	}
	if len(token) < 32 || strings.ContainsFunc(token, unicode.IsSpace) {
		return "", fmt.Errorf("http_intake: bearer token in %s must contain at least 32 non-whitespace bytes", cmp.Or(h.TokenFile, "$"+h.TokenEnv))
	}
	return token, nil
}

const maxTokenFileBytes = 4096

// ReadTokenFile reads a bearer token from a file only its owner can access.
func ReadTokenFile(path string) (string, error) {
	check := func(info os.FileInfo) error {
		if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > maxTokenFileBytes {
			return fmt.Errorf("token must be a private regular file (mode 0600 or stricter, at most %d bytes)", maxTokenFileBytes)
		}
		return nil
	}
	// Check before opening so a FIFO or device path cannot block indefinitely.
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if err := check(info); err != nil {
		return "", err
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	if info, err = file.Stat(); err != nil {
		return "", err
	}
	if err := check(info); err != nil {
		return "", err
	}
	data, err := io.ReadAll(io.LimitReader(file, maxTokenFileBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxTokenFileBytes {
		return "", fmt.Errorf("token file exceeds %d bytes", maxTokenFileBytes)
	}
	return strings.TrimSpace(string(data)), nil
}

// Node declares a peer and pins its public key. A retired node cannot home a
// channel.
type Node struct {
	Name      string `toml:"name" json:"name"`
	Address   string `toml:"address" json:"address,omitempty"`
	PublicKey string `toml:"public_key" json:"public_key,omitempty"`
	Retired   bool   `toml:"retired" json:"retired,omitempty"`
}

// JudgeConfig sets the global judge fallback order and work limits.
type JudgeConfig struct {
	Chain        []JudgeRunner `toml:"chain" json:"chain"`
	Final        types.Outcome `toml:"final" json:"final"`
	Concurrency  int           `toml:"concurrency" json:"concurrency"`
	ShadowPerDay int           `toml:"shadow_per_day" json:"shadow_per_day"`
	// VerifyAutoAnswer is an optional second opinion run only when the
	// primary judge auto-answers. It may upgrade the outcome to escalate.
	VerifyAutoAnswer *VerifyConfig `toml:"verify_auto_answer" json:"verify_auto_answer,omitempty"`
	// ShadowAuditRate samples this fraction (0 to 1) of live auto-answers,
	// chosen by a hash of the escalation ID, into shadow-audit.jsonl in the
	// data directory. ShadowAuditCmd, when set, receives each sampled record
	// as JSON on stdin, asynchronously and best effort.
	ShadowAuditRate float64  `toml:"shadow_audit_rate" json:"shadow_audit_rate,omitempty"`
	ShadowAuditCmd  []string `toml:"shadow_audit_cmd" json:"shadow_audit_cmd,omitempty"`
}

// VerifyConfig runs a verifier command. It reads {"envelope":...,"judged":...}
// on stdin and prints {"escalate":bool,"reason":"..."}. A failed verifier
// keeps the auto-answer unless FailClosed is set. Timeout defaults to 60s.
type VerifyConfig struct {
	Argv       []string          `toml:"argv" json:"argv"`
	Env        map[string]string `toml:"env" json:"env,omitempty"`
	Timeout    string            `toml:"timeout" json:"timeout,omitempty"`
	FailClosed bool              `toml:"fail_closed" json:"fail_closed,omitempty"`
}

// JudgeOverride replaces declared settings for one project. A nil Chain
// inherits the global chain. An explicitly empty Chain skips external judges.
type JudgeOverride struct {
	Chain        []JudgeRunner `toml:"chain" json:"chain"`
	Final        types.Outcome `toml:"final" json:"final,omitempty"`
	Concurrency  *int          `toml:"concurrency" json:"concurrency,omitempty"`
	ShadowPerDay *int          `toml:"shadow_per_day" json:"shadow_per_day,omitempty"`
}

// JudgeRunner executes an external judge. Timeout uses Go duration syntax,
// such as "30s". Attempts defaults to two on load when omitted.
type JudgeRunner struct {
	Argv     []string          `toml:"argv" json:"argv"`
	Env      map[string]string `toml:"env" json:"env,omitempty"`
	Timeout  string            `toml:"timeout" json:"timeout,omitempty"`
	Attempts int               `toml:"attempts" json:"attempts"`
}

// AlertsConfig defines the fallback chain for conditions that need human
// attention and the interval between repeated notifications in hours.
type AlertsConfig struct {
	Chain   []string `toml:"chain" json:"chain"`
	RepeatH int      `toml:"repeat_h" json:"repeat_h"`
	// OutOfBand carries alerts about the delivery path itself (an exhausted
	// delivery chain). It defaults to Chain. Point it at a surface that does
	// not share a failure mode with the human channels it reports on.
	OutOfBand []string `toml:"out_of_band" json:"out_of_band,omitempty"`
	// UndeliverableRequeue lists the waits, in Go duration syntax, before an
	// exhausted delivery chain is tried again. Each round sends an out-of-band
	// alert. When every round is spent the escalation closes undeliverable.
	// Empty keeps the old behavior: close on the first exhaustion.
	UndeliverableRequeue []string `toml:"undeliverable_requeue" json:"undeliverable_requeue,omitempty"`
}

// ChannelConfig declares a driver, its home, and its caps. AckTimeout uses Go
// duration syntax. Options are passed through as driver-specific JSON fields.
type ChannelConfig struct {
	Home       string   `toml:"home" json:"home"`
	Driver     string   `toml:"driver" json:"driver"`
	Argv       []string `toml:"argv" json:"argv,omitempty"`
	MaxOpen    int      `toml:"max_open" json:"max_open,omitempty"`
	MaxPer24H  int      `toml:"max_per_24h" json:"max_per_24h,omitempty"`
	AckTimeout string   `toml:"ack_timeout" json:"ack_timeout,omitempty"`
	// StaleAfter (Go duration) ages a delivered escalation that is still open
	// on this channel: it is re-delivered on StaleChain and, once that
	// succeeds, withdrawn here so the channel's open slot is freed.
	StaleAfter string `toml:"stale_after" json:"stale_after,omitempty"`
	// StaleChain is the ordered fallback used when StaleAfter elapses.
	StaleChain []string       `toml:"stale_chain" json:"stale_chain,omitempty"`
	Options    map[string]any `toml:"options" json:"options,omitempty"`
	// MinHumanTTL (Go duration) is the least time a human gets to answer on
	// this channel, whatever the agent's deadline. It defaults to 24h for
	// the async Desk driver and to none elsewhere; "0s" disables it.
	MinHumanTTL string `toml:"min_human_ttl" json:"min_human_ttl,omitempty"`
}

// ClassConfig defines a reserved class. Enabled defaults to the inherited
// value or true when the class has no parent.
type ClassConfig struct {
	Description string     `toml:"description" json:"description,omitempty"`
	Detect      []Detector `toml:"detect" json:"detect"`
	Requires    []string   `toml:"requires" json:"requires"`
	Enabled     *bool      `toml:"enabled" json:"enabled,omitempty"`
	// CannotExecute marks actions no agent can run. A judge that reports the
	// class cannot also auto-answer. Detector and claimed hints do not count.
	CannotExecute *bool `toml:"cannot_execute" json:"cannot_execute,omitempty"`
}

// Detector configures a generic policy detector primitive. Only the fields
// applicable to its Type are used.
type Detector struct {
	Type            string   `toml:"type" json:"type"`
	Any             []string `toml:"any" json:"any,omitempty"`
	Exempt          []string `toml:"exempt" json:"exempt,omitempty"`
	Field           string   `toml:"field" json:"field,omitempty"`
	TextRegex       string   `toml:"text_regex" json:"text_regex,omitempty"`
	Kind            string   `toml:"kind" json:"kind,omitempty"`
	RecurringPerDay *float64 `toml:"recurring_per_day" json:"recurring_per_day,omitempty"`
	OneTime         *float64 `toml:"one_time" json:"one_time,omitempty"`
}

// PrereqConfig checks a structured field or its text fallback and carries the
// message shown to the asker when the requirement is missing.
type PrereqConfig struct {
	Field     string `toml:"field" json:"field,omitempty"`
	TextRegex string `toml:"text_regex" json:"text_regex,omitempty"`
	Message   string `toml:"message" json:"message,omitempty"`
}

// ProjectConfig combines a policy pack with project-specific policy, routing,
// templates, and judge settings.
type ProjectConfig struct {
	ReturnOption        string   `toml:"return_option" json:"return_option,omitempty"`
	BatchChores         bool     `toml:"batch_chores" json:"batch_chores,omitempty"`
	SubscribeDuplicates bool     `toml:"subscribe_duplicates" json:"subscribe_duplicates,omitempty"`
	Extends             string   `toml:"extends" json:"extends,omitempty"`
	Mode                string   `toml:"mode" json:"mode,omitempty"`
	Prompt              string   `toml:"prompt" json:"prompt,omitempty"`
	PacketTemplate      string   `toml:"packet_template" json:"packet_template,omitempty"`
	PrecedentsCmd       []string `toml:"precedents_cmd" json:"precedents_cmd,omitempty"`
	// PrecedentsTimeout (Go duration) bounds PrecedentsCmd execution. Default 5s.
	PrecedentsTimeout string `toml:"precedents_timeout" json:"precedents_timeout,omitempty"`
	// PrecedentsFailClosed upgrades auto_answer to escalate when PrecedentsCmd fails.
	PrecedentsFailClosed bool `toml:"precedents_fail_closed" json:"precedents_fail_closed,omitempty"`
	// OnPrecedentCmd runs asynchronously with the created Precedent JSON on stdin
	// when an explicit standing precedent is recorded for this project.
	OnPrecedentCmd []string `toml:"on_precedent_cmd" json:"on_precedent_cmd,omitempty"`
	// MinHumanTTL (Go duration) is the least time an escalation stays open
	// for a human. The envelope deadline is only the agent's wait. Default 24h.
	MinHumanTTL       string                  `toml:"min_human_ttl" json:"min_human_ttl,omitempty"`
	Precedents        []StaticPrecedent       `toml:"precedent" json:"precedents,omitempty"`
	Routes            []Route                 `toml:"route" json:"routes"`
	Classes           map[string]ClassConfig  `toml:"class" json:"classes,omitempty"`
	Prereqs           map[string]PrereqConfig `toml:"prereq" json:"prereqs,omitempty"`
	Spend             SpendConfig             `toml:"spend" json:"spend"`
	BlockingWindowMin int                     `toml:"blocking_window_min" json:"blocking_window_min,omitempty"`
	Judge             *JudgeOverride          `toml:"judge" json:"judge,omitempty"`
}

// StaticPrecedent declares a project standing rule alongside the policy.
type StaticPrecedent struct {
	ID       string   `toml:"id" json:"id"`
	Classes  []string `toml:"classes" json:"classes"`
	RuleText string   `toml:"rule_text" json:"rule_text"`
}

// SpendConfig overrides the thresholds used by money policy detectors.
type SpendConfig struct {
	RecurringPerDay *float64 `toml:"recurring_per_day" json:"recurring_per_day,omitempty"`
	OneTime         *float64 `toml:"one_time" json:"one_time,omitempty"`
}

// Route is evaluated in declaration order. Empty Kind or Urgency and nil P0
// match any value. Nil Judge enables judging.
type Route struct {
	Kind    string        `toml:"kind" json:"kind,omitempty"`
	Urgency types.Urgency `toml:"urgency" json:"urgency,omitempty"`
	P0      *bool         `toml:"p0" json:"p0,omitempty"`
	Judge   *bool         `toml:"judge" json:"judge,omitempty"`
	Chain   []string      `toml:"chain" json:"chain"`
}

// DefaultMinHumanTTL is the least time a human gets to answer an escalation.
const DefaultMinHumanTTL = 24 * time.Hour

// HumanTTL returns the channel's minimum human answer window.
func (c ChannelConfig) HumanTTL() time.Duration {
	if c.MinHumanTTL == "" {
		if c.IsDesk() {
			return DefaultMinHumanTTL
		}
		return 0
	}
	return parseTTL(c.MinHumanTTL)
}

// HumanBy returns when the human's window closes on this channel: the later
// of the agent's deadline and the channel's minimum human TTL from now.
func (c ChannelConfig) HumanBy(deadline *time.Time, now time.Time) *time.Time {
	ttl := c.HumanTTL()
	if ttl <= 0 {
		return deadline
	}
	by := now.Add(ttl).UTC()
	if deadline != nil && deadline.After(by) {
		by = *deadline
	}
	return &by
}

// HumanTTL returns the project's minimum escalation lifetime.
func (p ProjectConfig) HumanTTL() time.Duration {
	if p.MinHumanTTL == "" {
		return DefaultMinHumanTTL
	}
	return parseTTL(p.MinHumanTTL)
}

// parseTTL treats an invalid value as zero; Validate rejects it on load.
func parseTTL(value string) time.Duration {
	d, err := time.ParseDuration(value)
	if err != nil || d < 0 {
		return 0
	}
	return d
}

// LoadNode reads node.toml, applies defaults, and expands ~/ paths.
func LoadNode(path string) (*NodeConfig, error) {
	cfg := &NodeConfig{DataDir: DefaultDataDir, ListenLocal: DefaultListenLocal, IdentityDir: filepath.Dir(path)}
	if err := decodeFile(path, cfg); err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.Name) == "" {
		return nil, fmt.Errorf("%s: name is required", path)
	}
	var err error
	cfg.DataDir, err = expandHome(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("%s: data_dir: %w", path, err)
	}
	cfg.CorpusDir, err = expandHome(cfg.CorpusDir)
	if err != nil {
		return nil, fmt.Errorf("%s: corpus_dir: %w", path, err)
	}
	return cfg, nil
}

func expandHome(path string) (string, error) {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if path == "~" {
		return home, nil
	}
	return filepath.Join(home, path[2:]), nil
}

// LoadConfig reads config.toml and applies fleet-wide defaults. Call Validate
// with the local name from node.toml before using it for routing.
func LoadConfig(path string) (*Config, error) {
	cfg := &Config{
		Version: 1,
		Judge: JudgeConfig{
			Final:        types.OutcomeEscalate,
			Concurrency:  1,
			ShadowPerDay: 60,
		},
		Alerts:     AlertsConfig{RepeatH: 6},
		HTTPIntake: HTTPIntakeConfig{MaxBodyBytes: DefaultHTTPIntakeMaxBody},
	}
	if err := decodeFile(path, cfg); err != nil {
		return nil, err
	}
	applyRunnerDefaults(cfg.Judge.Chain)
	for _, project := range cfg.Projects {
		if project.Judge != nil {
			applyRunnerDefaults(project.Judge.Chain)
		}
	}
	return cfg, nil
}

func applyRunnerDefaults(chain []JudgeRunner) {
	for i := range chain {
		if chain[i].Attempts == 0 {
			chain[i].Attempts = 2
		}
	}
}

func decodeFile(path string, dst any) error {
	meta, err := toml.DecodeFile(path, dst)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if keys := meta.Undecoded(); len(keys) > 0 {
		return fmt.Errorf("%s: unknown TOML key %q", path, keys[0])
	}
	return nil
}

// ConfigHash returns the lowercase SHA-256 of the JSON fleet config. JSON
// sorts map keys and preserves ordered fallback chains.
func ConfigHash(cfg *Config) (string, error) {
	body, err := json.Marshal(cfg)
	if err != nil {
		return "", fmt.Errorf("encode config: %w", err)
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]), nil
}

// ResolveMode uses cfgMode when override is nil. For an unreadable override,
// pass a pointer to an empty string. Unknown values fail safe to shadow.
func ResolveMode(override *string, cfgMode string) string {
	if override != nil {
		cfgMode = *override
	}
	switch cfgMode {
	case ModeOff, ModeShadow, ModeLive:
		return cfgMode
	default:
		return ModeShadow
	}
}
func (c ChannelConfig) IsDesk() bool { return c.Driver == "anx_desk" || c.Driver == "anx" }

// GuardBatch keeps offline evaluation and live routing aligned before a
// subscription target is checked against the live store.
func (p ProjectConfig) GuardBatch(env types.Envelope, j *types.Judged) {
	eligible := env.EffectiveKind() == types.DefaultKind && env.ApprovalRequirement == "" && !env.P0 && j.Urgency != types.UrgencyBlocking
	if j.Outcome == types.OutcomeChore && (!eligible || !p.BatchChores || env.Callback == nil || env.Callback.Type != types.CallbackExec) {
		j.Outcome = types.OutcomeEscalate
		// Keep the reason a policy guard already replaced the judge's outcome.
		if j.Guard != "" {
			j.Guard += "; "
		}
		j.Guard += "batching unavailable"
	}
	if !eligible || !p.SubscribeDuplicates || j.Outcome != types.OutcomeEscalate {
		j.DuplicateOf = ""
	}
}
