package integration

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
)

// Servers a real Codex 0.177 adds to the configured ones: the ChatGPT
// connectors, and the servers of plugins, which can be off by default.
const (
	fixtureAppsServer = "codex_apps"
	fixturePlugin     = "fixture-plugin@fixture-market"
)

var fixturePluginServers = map[string]bool{"plugin-on": true, "plugin-off": false}

type mcpServerSwitch struct {
	Enabled *bool `json:"enabled"`
}

func (s mcpServerSwitch) or(fallback bool) bool {
	if s.Enabled != nil {
		return *s.Enabled
	}
	return fallback
}

// mcpFixtureThread answers like a real Codex: which servers a thread runs
// follows from the configuration and the overrides it started with.
type mcpFixtureThread struct {
	Apps    *bool                      `json:"features.apps"`
	Servers map[string]mcpServerSwitch `json:"mcp_servers"`
	Plugins map[string]struct {
		Servers map[string]mcpServerSwitch `json:"mcp_servers"`
	} `json:"plugins"`
}

func (f mcpFixtureThread) servers(dir string) ([]map[string]any, error) {
	configured, err := readFixtureMCPServers(dir)
	if err != nil {
		return nil, err
	}
	for name := range f.Servers {
		if _, ok := configured[name]; !ok {
			return nil, fmt.Errorf("failed to load configuration: invalid transport in mcp_servers.%s", name)
		}
	}

	var servers []map[string]any
	add := func(name, plugin string, enabled bool) {
		server := map[string]any{"name": name, "pluginId": nil, "runtimeStatus": "disabled"}
		if plugin != "" {
			server["pluginId"] = plugin
		}
		if enabled {
			server["runtimeStatus"] = "connected"
		}
		servers = append(servers, server)
	}
	if f.Apps == nil || *f.Apps {
		add(fixtureAppsServer, "", true)
	}
	for _, name := range slices.Sorted(maps.Keys(configured)) {
		add(name, "", f.Servers[name].or(configured[name].or(true)))
	}
	for _, name := range slices.Sorted(maps.Keys(fixturePluginServers)) {
		add(name, fixturePlugin, f.Plugins[fixturePlugin].Servers[name].or(fixturePluginServers[name]))
	}
	return servers, nil
}

func readFixtureMCPServers(dir string) (map[string]mcpServerSwitch, error) {
	type settings struct {
		Servers map[string]mcpServerSwitch `json:"mcp_servers"`
	}
	servers := make(map[string]mcpServerSwitch)
	for _, name := range []string{"config", "thread-config"} {
		data, err := os.ReadFile(filepath.Join(dir, name+".json"))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var response struct {
			Result struct {
				Config settings
				Layers []struct{ Config settings }
			}
		}
		if err := json.Unmarshal(data, &response); err != nil {
			return nil, err
		}
		maps.Copy(servers, response.Result.Config.Servers)
		for _, layer := range response.Result.Layers {
			maps.Copy(servers, layer.Config.Servers)
		}
	}
	return servers, nil
}
