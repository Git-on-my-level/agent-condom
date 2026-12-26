package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func TestLoadNode(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	node, err := config.LoadNode(writeTOML(t, `name = "node-a"
corpus_dir = "~/corpus"`))
	if err != nil {
		t.Fatal(err)
	}
	if node.Name != "node-a" || node.ListenLocal != config.DefaultListenLocal || node.ListenPeer != "" {
		t.Errorf("unexpected node defaults: %+v", node)
	}
	if node.DataDir != filepath.Join(home, ".local/state/acdm") || node.CorpusDir != filepath.Join(home, "corpus") {
		t.Errorf("unexpected node paths: %+v", node)
	}
	if _, err := config.LoadNode(writeTOML(t, `listen_peer = "10.0.0.10:7466"`)); err == nil {
		t.Error("LoadNode accepted a missing name")
	}
}

func TestLoadConfig(t *testing.T) {
	cfg, err := config.LoadConfig(writeTOML(t, `
version = 1

[[node]]
name = "node-a"
address = "10.0.0.10:7466"
public_key = "example-pin"

[alerts]
chain = ["local"]

[[judge.chain]]
argv = ["judge", "--request", "{request_file}"]
timeout = "30s"

[channel.local]
driver = "exec"
home = "node-a"
argv = ["surface"]
max_open = 5
max_per_24h = 12
ack_timeout = "15s"
[channel.local.options]
label = "primary"

[class.review]
description = "Requires review"
detect = [
  { type = "money_threshold", recurring_per_day = 50, one_time = 500 },
  { type = "regex", any = ['\breview\b'], exempt = ['\bpreview\b'] },
]
requires = ["summary"]

[prereq.summary]
field = "summary"
text_regex = '\w+'
message = "Provide a summary"

[project.project-alpha]
extends = "builtin:minimal"
mode = "live"
prompt = "Assess the request"
packet_template = "{{.Topic}}"
precedents_cmd = ["rules", "list"]
blocking_window_min = 15

[project.project-alpha.spend]
one_time = 0

[project.project-alpha.class.review]
enabled = false

[project.project-alpha.prereq.summary]
text_regex = 'summary:'

[project.project-alpha.judge]
final = "bounce"
shadow_per_day = 0
chain = []

[[project.project-alpha.precedent]]
id = "rule-1"
classes = ["review"]
rule_text = "Routine updates may proceed"

[[project.project-alpha.route]]
kind = "decision"
urgency = "blocking"
p0 = false
judge = false
chain = ["local"]
`))
	if err != nil {
		t.Fatal(err)
	}
	if err := config.Validate(cfg, "node-a"); err != nil {
		t.Fatal(err)
	}
	if cfg.Judge.Final != types.OutcomeEscalate || cfg.Judge.Concurrency != 1 ||
		cfg.Judge.ShadowPerDay != 60 || cfg.Alerts.RepeatH != 6 || cfg.Judge.Chain[0].Attempts != 2 {
		t.Errorf("unexpected fleet defaults: %+v", cfg)
	}
	channel := cfg.Channels["local"]
	if channel.Options["label"] != "primary" || channel.MaxOpen != 5 || channel.MaxPer24H != 12 {
		t.Errorf("unexpected channel: %+v", channel)
	}
	detector := cfg.Classes["review"].Detect[0]
	if detector.RecurringPerDay == nil || *detector.RecurringPerDay != 50 {
		t.Errorf("unexpected detector: %+v", detector)
	}
	project := cfg.Projects["project-alpha"]
	if project.Judge == nil || project.Judge.Final != types.OutcomeBounce ||
		project.Judge.ShadowPerDay == nil || *project.Judge.ShadowPerDay != 0 ||
		project.Judge.Chain == nil || len(project.Judge.Chain) != 0 {
		t.Errorf("unexpected project judge override: %+v", project.Judge)
	}
	route := project.Routes[0]
	enabled := project.Classes["review"].Enabled
	if route.Judge == nil || *route.Judge || route.P0 == nil || *route.P0 ||
		enabled == nil || *enabled || project.Spend.OneTime == nil || *project.Spend.OneTime != 0 ||
		len(project.Precedents) != 1 || project.Precedents[0].ID != "rule-1" {
		t.Errorf("unexpected project overrides: %+v", project)
	}

	if _, err := config.LoadConfig(writeTOML(t, "versoin = 1")); err == nil || !strings.Contains(err.Error(), "versoin") {
		t.Errorf("unknown TOML key was not diagnosed: %v", err)
	}
}

func TestValidate(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*config.Config)
		want string
	}{
		{"wildcard local tail", func(*config.Config) {}, ""},
		{"named local tail", func(c *config.Config) {
			c.Alerts.Chain = []string{"remote", "local"}
			c.Projects["project-alpha"].Routes[0].Chain = []string{"remote", "local"}
		}, ""},
		{"route tail on peer", func(c *config.Config) {
			p := c.Projects["project-alpha"]
			p.Routes = append(p.Routes, config.Route{Chain: []string{"local", "remote"}})
			c.Projects["project-alpha"] = p
		}, "project.project-alpha.route[1].chain: R2"},
		{"alert tail on peer", func(c *config.Config) {
			c.Alerts.Chain = []string{"wildcard", "remote"}
		}, "alerts.chain: R2"},
		{"missing alerts chain", func(c *config.Config) {
			c.Alerts.Chain = nil
		}, "alerts.chain: R2"},
		{"empty route chain", func(c *config.Config) {
			c.Projects["project-alpha"].Routes[0].Chain = nil
		}, "route[0].chain: R2"},
		{"unknown intermediate channel", func(c *config.Config) {
			c.Alerts.Chain = []string{"typo", "wildcard"}
		}, "unknown channel"},
		{"unknown channel home", func(c *config.Config) {
			c.Channels["extra"] = config.ChannelConfig{Home: "node-c"}
		}, "unknown home"},
		{"retired channel home", func(c *config.Config) {
			c.Nodes[1].Retired = true
		}, "retired home"},
		{"missing channel home", func(c *config.Config) {
			c.Channels["extra"] = config.ChannelConfig{}
		}, "unknown home"},
		{"invalid extends", func(c *config.Config) {
			p := c.Projects["project-alpha"]
			p.Extends = "builtin:missing"
			c.Projects["project-alpha"] = p
		}, "unknown policy pack"},
		{"invalid global detector regex", func(c *config.Config) {
			c.Classes = map[string]config.ClassConfig{"review": {Detect: []config.Detector{{Exempt: []string{"["}}}}}
		}, "class.review.detect[0]"},
		{"valid requeue and aging", func(c *config.Config) {
			c.Alerts.OutOfBand = []string{"wildcard"}
			c.Alerts.UndeliverableRequeue = []string{"30m", "2h"}
			ch := c.Channels["remote"]
			ch.StaleAfter, ch.StaleChain = "24h", []string{"wildcard"}
			c.Channels["remote"] = ch
		}, ""},
		{"bad requeue duration", func(c *config.Config) {
			c.Alerts.UndeliverableRequeue = []string{"soon"}
		}, "alerts.undeliverable_requeue[0]"},
		{"out of band tail on peer", func(c *config.Config) {
			c.Alerts.OutOfBand = []string{"remote"}
		}, "alerts.out_of_band: R2"},
		{"stale chain without duration", func(c *config.Config) {
			ch := c.Channels["remote"]
			ch.StaleChain = []string{"wildcard"}
			c.Channels["remote"] = ch
		}, "channel.remote.stale_after"},
		{"stale chain loops to itself", func(c *config.Config) {
			ch := c.Channels["wildcard"]
			ch.StaleAfter, ch.StaleChain = "1h", []string{"wildcard"}
			c.Channels["wildcard"] = ch
		}, "must not include the channel itself"},
		{"valid human TTLs and judge hooks", func(c *config.Config) {
			ch := c.Channels["remote"]
			ch.MinHumanTTL = "0s"
			c.Channels["remote"] = ch
			p := c.Projects["project-alpha"]
			p.MinHumanTTL = "48h"
			c.Projects["project-alpha"] = p
			c.Judge.VerifyAutoAnswer = &config.VerifyConfig{Argv: []string{"verify"}, Timeout: "30s"}
			c.Judge.ShadowAuditRate = 0.05
		}, ""},
		{"bad channel human TTL", func(c *config.Config) {
			ch := c.Channels["remote"]
			ch.MinHumanTTL = "-1h"
			c.Channels["remote"] = ch
		}, "channel.remote.min_human_ttl"},
		{"bad project human TTL", func(c *config.Config) {
			p := c.Projects["project-alpha"]
			p.MinHumanTTL = "a day"
			c.Projects["project-alpha"] = p
		}, "project.project-alpha.min_human_ttl"},
		{"verifier without a command", func(c *config.Config) {
			c.Judge.VerifyAutoAnswer = &config.VerifyConfig{}
		}, "judge.verify_auto_answer.argv"},
		{"shadow audit rate above one", func(c *config.Config) {
			c.Judge.ShadowAuditRate = 1.5
		}, "judge.shadow_audit_rate"},
		{"shadow audit cmd with empty executable", func(c *config.Config) {
			c.Judge.ShadowAuditCmd = []string{""}
		}, "judge.shadow_audit_cmd"},
		{"invalid project prerequisite regex", func(c *config.Config) {
			p := c.Projects["project-alpha"]
			p.Prereqs = map[string]config.PrereqConfig{"summary": {TextRegex: "("}}
			c.Projects["project-alpha"] = p
		}, "project.project-alpha.prereq.summary.text_regex"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfig()
			tc.edit(cfg)
			err := config.Validate(cfg, "node-a")
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestHumanTTLDefaults(t *testing.T) {
	day := config.DefaultMinHumanTTL
	for _, tc := range []struct {
		ch   config.ChannelConfig
		want time.Duration
	}{
		{config.ChannelConfig{Driver: "anx"}, day},
		{config.ChannelConfig{Driver: "anx", MinHumanTTL: "0s"}, 0},
		{config.ChannelConfig{Driver: "exec"}, 0},
		{config.ChannelConfig{Driver: "exec", MinHumanTTL: "2h"}, 2 * time.Hour},
	} {
		if got := tc.ch.HumanTTL(); got != tc.want {
			t.Errorf("%+v: HumanTTL = %s, want %s", tc.ch, got, tc.want)
		}
	}
	if got := (config.ProjectConfig{}).HumanTTL(); got != day {
		t.Errorf("project default = %s", got)
	}
	if got := (config.ProjectConfig{MinHumanTTL: "0s"}).HumanTTL(); got != 0 {
		t.Errorf("project 0s = %s", got)
	}
}

func TestConfigHash(t *testing.T) {
	a := validConfig()
	b := validConfig()
	a.Channels["wildcard"] = config.ChannelConfig{Home: "*", Options: map[string]any{"label": "primary", "level": 2}}
	b.Channels = map[string]config.ChannelConfig{
		"wildcard": {Options: map[string]any{"level": 2, "label": "primary"}, Home: "*"},
		"remote":   {Home: "node-b"},
		"local":    {Home: "node-a"},
	}
	hash := configHash(t, a)
	if other := configHash(t, b); hash != other {
		t.Errorf("map ordering changed config hash: %s != %s", hash, other)
	}
	b.Alerts.Chain = []string{"wildcard", "remote"}
	if hash == configHash(t, b) {
		t.Error("changing fallback order did not change config hash")
	}
}

func TestResolveMode(t *testing.T) {
	for _, tc := range []struct {
		name     string
		override *string
		mode     string
		want     string
	}{
		{"configured live", nil, "live", "live"},
		{"configured off", nil, "off", "off"},
		{"missing configured mode", nil, "", "shadow"},
		{"unknown configured mode", nil, "unexpected", "shadow"},
		{"local override", ptr("off"), "live", "off"},
		{"unknown override", ptr("unexpected"), "live", "shadow"},
		{"unreadable override", ptr(""), "live", "shadow"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := config.ResolveMode(tc.override, tc.mode); got != tc.want {
				t.Errorf("ResolveMode = %q, want %q", got, tc.want)
			}
		})
	}
}

func validConfig() *config.Config {
	return &config.Config{
		Version: 1,
		Nodes:   []config.Node{{Name: "node-a"}, {Name: "node-b"}},
		Channels: map[string]config.ChannelConfig{
			"remote": {Home: "node-b"}, "local": {Home: "node-a"}, "wildcard": {Home: "*"},
		},
		Alerts: config.AlertsConfig{Chain: []string{"remote", "wildcard"}},
		Projects: map[string]config.ProjectConfig{
			"project-alpha": {Routes: []config.Route{{Chain: []string{"remote", "wildcard"}}}},
		},
	}
}

func writeTOML(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fixture.toml")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func configHash(t *testing.T, cfg *config.Config) string {
	t.Helper()
	hash, err := config.ConfigHash(cfg)
	if err != nil || len(hash) != 64 {
		t.Fatalf("ConfigHash = %q, %v", hash, err)
	}
	return hash
}

func ptr(s string) *string { return &s }
