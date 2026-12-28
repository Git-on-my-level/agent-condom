package config_test

import (
	"strings"
	"testing"

	"github.com/Git-on-my-level/agent-condom/internal/config"
)

func TestValidateProjectPrecedentSettings(t *testing.T) {
	base := func(p config.ProjectConfig) *config.Config {
		return &config.Config{
			Version: 1,
			Nodes:   []config.Node{{Name: "n1"}},
			Alerts:  config.AlertsConfig{Chain: []string{"inbox"}, RepeatH: 6},
			Channels: map[string]config.ChannelConfig{
				"inbox": {Home: "n1", Driver: "inbox"},
			},
			Projects: map[string]config.ProjectConfig{"default": p},
		}
	}
	valid := config.ProjectConfig{
		Routes:            []config.Route{{Chain: []string{"inbox"}}},
		PrecedentsCmd:     []string{"/bin/true"},
		PrecedentsTimeout: "15s",
		OnPrecedentCmd:    []string{"/bin/true"},
	}
	if err := config.Validate(base(valid), "n1"); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	for _, tc := range []struct {
		name string
		mut  func(*config.ProjectConfig)
		want string
	}{
		{"bad timeout", func(p *config.ProjectConfig) { p.PrecedentsTimeout = "-5s" }, "precedents_timeout"},
		{"empty precedents_cmd", func(p *config.ProjectConfig) { p.PrecedentsCmd = []string{""} }, "precedents_cmd"},
		{"empty on_precedent_cmd", func(p *config.ProjectConfig) { p.OnPrecedentCmd = []string{""} }, "on_precedent_cmd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := valid
			tc.mut(&p)
			if err := config.Validate(base(p), "n1"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want error containing %q", err, tc.want)
			}
		})
	}
}
