package config

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Validate checks channel homes, local fallback (R2), pack references, and
// regular expressions. It does not mutate cfg.
func Validate(cfg *Config, localNodeName string) error {
	if cfg == nil {
		return fmt.Errorf("config is required")
	}
	if strings.TrimSpace(localNodeName) == "" || localNodeName == "*" {
		return fmt.Errorf("invalid local node name %q", localNodeName)
	}
	nodes := make(map[string]Node, len(cfg.Nodes))
	for _, node := range cfg.Nodes {
		if strings.TrimSpace(node.Name) == "" || node.Name == "*" {
			return fmt.Errorf("invalid node name %q", node.Name)
		}
		if _, exists := nodes[node.Name]; exists {
			return fmt.Errorf("duplicate node %q", node.Name)
		}
		nodes[node.Name] = node
	}
	for name, channel := range cfg.Channels {
		if channel.Home == "*" {
			continue
		}
		node, exists := nodes[channel.Home]
		if !exists {
			return fmt.Errorf("channel %q has unknown home %q", name, channel.Home)
		}
		if node.Retired {
			return fmt.Errorf("channel %q has retired home %q", name, channel.Home)
		}
	}
	if err := validateChain(cfg.Alerts.Chain, cfg.Channels, localNodeName, "alerts.chain"); err != nil {
		return err
	}
	if err := validatePatterns("", cfg.Classes, cfg.Prereqs); err != nil {
		return err
	}
	for name, project := range cfg.Projects {
		path := fmt.Sprintf("project.%s", name)
		switch project.Extends {
		case "", "builtin:swe-ops", "builtin:homelab", "builtin:minimal":
		default:
			return fmt.Errorf("%s.extends: unknown policy pack %q", path, project.Extends)
		}
		for i, route := range project.Routes {
			routePath := fmt.Sprintf("%s.route[%d].chain", path, i)
			if err := validateChain(route.Chain, cfg.Channels, localNodeName, routePath); err != nil {
				return err
			}
		}
		if err := validatePatterns(path+".", project.Classes, project.Prereqs); err != nil {
			return err
		}
	}
	return nil
}

func validateChain(chain []string, channels map[string]ChannelConfig, local, path string) error {
	if len(chain) == 0 {
		return fmt.Errorf("%s: R2 requires a nonempty chain with a local fallback", path)
	}
	for _, name := range chain {
		if _, exists := channels[name]; !exists {
			return fmt.Errorf("%s: unknown channel %q", path, name)
		}
	}
	last := chain[len(chain)-1]
	if home := channels[last].Home; home != "*" && home != local {
		return fmt.Errorf("%s: R2 requires a local fallback, channel %q is homed on %q", path, last, home)
	}
	return nil
}

func validatePatterns(prefix string, classes map[string]ClassConfig, prereqs map[string]PrereqConfig) error {
	for name, class := range classes {
		for i, detector := range class.Detect {
			path := fmt.Sprintf("%sclass.%s.detect[%d]", prefix, name, i)
			for _, pattern := range slices.Concat(detector.Any, detector.Exempt, []string{detector.TextRegex}) {
				if _, err := regexp.Compile(pattern); err != nil {
					return fmt.Errorf("%s: %w", path, err)
				}
			}
		}
	}
	for name, prereq := range prereqs {
		if _, err := regexp.Compile(prereq.TextRegex); err != nil {
			return fmt.Errorf("%sprereq.%s.text_regex: %w", prefix, name, err)
		}
	}
	return nil
}
