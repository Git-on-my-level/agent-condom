package config

import (
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/netaddr"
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
	if err := validateHTTPIntake(cfg.HTTPIntake); err != nil {
		return err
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
	if len(cfg.Alerts.OutOfBand) > 0 {
		if err := validateChain(cfg.Alerts.OutOfBand, cfg.Channels, localNodeName, "alerts.out_of_band"); err != nil {
			return err
		}
	}
	for i, wait := range cfg.Alerts.UndeliverableRequeue {
		if d, err := time.ParseDuration(wait); err != nil || d <= 0 {
			return fmt.Errorf("alerts.undeliverable_requeue[%d]: invalid positive duration %q", i, wait)
		}
	}
	for name, channel := range cfg.Channels {
		if err := validateTTL("channel."+name, channel.MinHumanTTL); err != nil {
			return err
		}
	}
	validFinal := func(final string) bool {
		return slices.Contains([]string{"", "auto_answer", "bounce", "escalate", "hold"}, final)
	}
	if !validFinal(string(cfg.Judge.Final)) {
		return fmt.Errorf("invalid judge.final %q", cfg.Judge.Final)
	}
	for name, project := range cfg.Projects {
		if project.Judge != nil && !validFinal(string(project.Judge.Final)) {
			return fmt.Errorf("project %s: invalid judge.final %q", name, project.Judge.Final)
		}
	}
	if err := validateJudgeHooks(cfg.Judge); err != nil {
		return err
	}
	for name, channel := range cfg.Channels {
		if channel.StaleAfter == "" && len(channel.StaleChain) == 0 {
			continue
		}
		path := fmt.Sprintf("channel.%s", name)
		if d, err := time.ParseDuration(channel.StaleAfter); err != nil || d <= 0 {
			return fmt.Errorf("%s.stale_after: invalid positive duration %q", path, channel.StaleAfter)
		}
		if slices.Contains(channel.StaleChain, name) {
			return fmt.Errorf("%s.stale_chain: must not include the channel itself", path)
		}
		if err := validateChain(channel.StaleChain, cfg.Channels, localNodeName, path+".stale_chain"); err != nil {
			return err
		}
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
		if err := validateTTL(path, project.MinHumanTTL); err != nil {
			return err
		}
		if len(project.PrecedentsCmd) > 0 && project.PrecedentsCmd[0] == "" {
			return fmt.Errorf("%s.precedents_cmd: a command is required", path)
		}
		if project.PrecedentsTimeout != "" {
			if d, err := time.ParseDuration(project.PrecedentsTimeout); err != nil || d <= 0 {
				return fmt.Errorf("%s.precedents_timeout: invalid positive duration %q", path, project.PrecedentsTimeout)
			}
		}
		if len(project.OnPrecedentCmd) > 0 && project.OnPrecedentCmd[0] == "" {
			return fmt.Errorf("%s.on_precedent_cmd: a command is required", path)
		}
	}
	return nil
}

func validateHTTPIntake(h HTTPIntakeConfig) error {
	if h.MaxBodyBytes < 0 {
		return fmt.Errorf("http_intake.max_body_bytes: must be positive")
	}
	if !h.Enabled {
		return nil
	}
	if strings.TrimSpace(h.Listen) == "" {
		return fmt.Errorf("http_intake.listen: an address is required, for example 127.0.0.1:8787")
	}
	host, port, err := net.SplitHostPort(h.Listen)
	if err != nil {
		return fmt.Errorf("http_intake.listen: invalid HOST:PORT %q", h.Listen)
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return fmt.Errorf("http_intake.listen: invalid port in %q", h.Listen)
	}
	if host == "" {
		return fmt.Errorf("http_intake.listen: refusing unspecified host in %q; bind to a loopback, private, or overlay address", h.Listen)
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.IsUnspecified() || !netaddr.Private(ip) {
			return fmt.Errorf("http_intake.listen: refusing cleartext bind on public or unspecified address %q", h.Listen)
		}
	}
	hasEnv, hasFile := strings.TrimSpace(h.TokenEnv) != "", strings.TrimSpace(h.TokenFile) != ""
	if !hasEnv && !hasFile {
		return fmt.Errorf("http_intake: token_env or token_file is required; unauthenticated intake is not supported")
	}
	if hasEnv && hasFile {
		return fmt.Errorf("http_intake: set token_env or token_file, not both")
	}
	return nil
}

func validateTTL(path, value string) error {
	if value == "" {
		return nil
	}
	if d, err := time.ParseDuration(value); err != nil || d < 0 {
		return fmt.Errorf("%s.min_human_ttl: invalid nonnegative duration %q", path, value)
	}
	return nil
}

func validateJudgeHooks(judge JudgeConfig) error {
	if v := judge.VerifyAutoAnswer; v != nil {
		if len(v.Argv) == 0 || v.Argv[0] == "" {
			return fmt.Errorf("judge.verify_auto_answer.argv: a command is required")
		}
		if v.Timeout != "" {
			if d, err := time.ParseDuration(v.Timeout); err != nil || d <= 0 {
				return fmt.Errorf("judge.verify_auto_answer.timeout: invalid positive duration %q", v.Timeout)
			}
		}
	}
	if r := judge.ShadowAuditRate; r < 0 || r > 1 || r != r {
		return fmt.Errorf("judge.shadow_audit_rate: %v is outside 0 to 1", r)
	}
	if len(judge.ShadowAuditCmd) > 0 && judge.ShadowAuditCmd[0] == "" {
		return fmt.Errorf("judge.shadow_audit_cmd: a command is required")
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
