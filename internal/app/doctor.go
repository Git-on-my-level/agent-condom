package app

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/api"
	"github.com/Git-on-my-level/agent-condom/internal/cli"
	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/internal/driver"
	"github.com/Git-on-my-level/agent-condom/internal/judge"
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
	for name, project := range cfg.Projects {
		add("project."+name+".prompt", "valid", judge.ValidatePrompt(project.Prompt))
		add("project."+name+".packet_template", "valid", driver.ValidateTemplates(map[string]any{"packet_template": project.PacketTemplate}))
	}
	for name, ch := range cfg.Channels {
		if !isLocal(ch, node.Name) {
			continue
		}
		_, err := driver.NewDriver(ch, driver.Dependencies{})
		add("channel."+name+".driver", ch.Driver, err)
		add("channel."+name+".templates", "valid", driver.ValidateTemplates(ch.Options))
	}
	health, err := healthCheck(ctx, node)
	if err == nil && !health.OK {
		err = errors.New("node reported unhealthy")
	}
	add("/healthz", "node reachable", err)
	slices.SortFunc(checks, func(a, b cli.Check) int { return strings.Compare(a.Name, b.Name) })
	return checks, nil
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
	results := []cli.FleetNode{{Status: status}}
	for _, peer := range cfg.Nodes {
		if peer.Name != node.Name && !peer.Retired {
			results = append(results, cli.FleetNode{
				Status: types.PeerStatus{Node: peer.Name},
				Error:  "peer status requires multi-node support",
			})
		}
	}
	return results, nil
}
