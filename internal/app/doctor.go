package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/api"
	"github.com/Git-on-my-level/agent-condom/internal/cli"
	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/driver"
	"github.com/Git-on-my-level/agent-condom/internal/judge"
	"github.com/Git-on-my-level/agent-condom/internal/peer"
	"github.com/Git-on-my-level/agent-condom/internal/types"
)

func (r Runtime) Doctor(ctx context.Context, node *config.NodeConfig, cfg *config.Config) ([]cli.Check, error) {
	checks := []cli.Check{{Name: "node", Detail: "loaded local node config", OK: true}}
	add := func(name, detail string, err error) {
		if err != nil {
			detail = err.Error()
		}
		checks = append(checks, cli.Check{Name: name, Detail: detail, OK: err == nil})
	}
	if node.DataDir == "" {
		add("data_dir", "", errors.New("data_dir is required"))
	}
	_, err := newEvaluator(cfg, r.clock())
	add("policy", "compiled configured policy packs", err)
	checks = append(checks, judgeCheck(cfg))
	for name, project := range cfg.Projects {
		add("project."+name+".prompt", "valid", judge.ValidatePrompt(project.Prompt))
		add("project."+name+".packet_template", "valid", driver.ValidateTemplates(map[string]any{"packet_template": project.PacketTemplate}))
	}
	for name, ch := range cfg.Channels {
		if !isLocal(ch, node.Name) {
			continue
		}
		_, err := driver.NewDriver(driver.WithChannelName(ch, name), driver.Dependencies{})
		add("channel."+name+".driver", ch.Driver, err)
		add("channel."+name+".templates", "valid", driver.ValidateTemplates(ch.Options))
	}
	if cfg.HTTPIntake.Enabled {
		_, err := cfg.HTTPIntake.Token()
		add("http_intake", "token available for "+cfg.HTTPIntake.Listen, err)
	}
	health, err := healthCheck(ctx, node)
	if err == nil && !health.OK {
		err = errors.New("node reported unhealthy")
	}
	if err != nil {
		err = fmt.Errorf("%w (start it with acdm service install, or acdm serve in a terminal)", err)
	}
	add("/healthz", "node reachable", err)
	network, err := openPeerNetwork(node, cfg)
	if err != nil {
		add("peer.identity", "", err)
	}
	if network != nil {
		defer network.client.CloseIdleConnections()
		add("peer.identity", "loaded peer identity and configured pins", nil)
		monitor := peer.NewPeerMonitor(network.client, network.hash, r.clock(), nil)
		if err := monitor.Check(ctx); err != nil {
			return nil, err
		}
		for _, remote := range cfg.Nodes {
			if remote.Name == node.Name || remote.Retired {
				continue
			}
			state := monitor.Health(remote.Name)
			name := "peer." + remote.Name
			switch {
			case state.Failed:
				add(name+".health", "", errors.New("peer unreachable"))
			case state.Skew:
				add(name+".health", "peer reachable", nil)
				add(name+".config_hash", "", errors.New("config hash differs"))
			default:
				add(name+".health", "peer reachable", nil)
				add(name+".config_hash", "config hash matches", nil)
			}
		}
	}
	slices.SortFunc(checks, func(a, b cli.Check) int { return strings.Compare(a.Name, b.Name) })
	return checks, nil
}

// judgeCheck warns when no judge runner is configured anywhere: every ask
// without a reserved class then escalates through judge.final.
func judgeCheck(cfg *config.Config) cli.Check {
	total := len(cfg.Judge.Chain)
	for _, project := range cfg.Projects {
		if project.Judge != nil {
			total += len(project.Judge.Chain)
		}
	}
	if total == 0 {
		final := cfg.Judge.Final
		if final == "" {
			final = types.OutcomeEscalate
		}
		consequence := "every ask without a reserved class escalates"
		switch final {
		case types.OutcomeHold:
			consequence = "non-P0 judged requests wait for a judge"
		case types.OutcomeAutoAnswer:
			consequence = "every ask without a reserved class is auto-answered with no judge review"
		case types.OutcomeBounce:
			consequence = "every decision ask without a reserved class bounces"
		}
		return cli.Check{Name: "judge", Detail: fmt.Sprintf("no judge configured: judge.final = %s applies, so %s. See docs/judges.md", final, consequence), Warn: true}
	}
	return cli.Check{Name: "judge", Detail: fmt.Sprintf("%d judge runner(s) configured", total), OK: true}
}

func healthCheck(ctx context.Context, node *config.NodeConfig) (api.Health, error) {
	client, err := api.NewClient(node.ListenLocal)
	if err != nil {
		return api.Health{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return client.Health(ctx)
}

func (r Runtime) FleetStatus(ctx context.Context, node *config.NodeConfig, cfg *config.Config) ([]cli.FleetNode, error) {
	client, err := api.NewClient(node.ListenLocal)
	if err != nil {
		return nil, err
	}
	status, err := client.Status(ctx)
	if err != nil {
		return nil, err
	}
	results := []cli.FleetNode{{Status: status, Health: &types.PeerHealth{Node: status.Node, OK: true}}}
	network, err := openPeerNetwork(node, cfg)
	if err != nil || network == nil {
		return results, err
	}
	defer network.client.CloseIdleConnections()
	monitor := peer.NewPeerMonitor(network.client, network.hash, r.clock(), nil)
	for _, remote := range monitor.FleetStatus(ctx) {
		if remote.Unreachable {
			results = append(results, cli.FleetNode{
				Status: types.PeerStatus{Node: remote.Node},
				Error:  fmt.Sprintf("peer %s unreachable", remote.Node),
			})
			continue
		}
		results = append(results, cli.FleetNode{
			Status: *remote.Status, Health: remote.Health, ConfigSkew: remote.ConfigSkew,
		})
	}
	return results, nil
}
