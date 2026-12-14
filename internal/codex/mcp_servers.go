package codex

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// Only decode server names. The values can contain credentials.
type mcpServerNames map[string]struct{}

// codexAppsServer serves the ChatGPT connectors. Codex builds it in, so the
// configuration has no entry for it; the apps feature turns it on and off.
const codexAppsServer = "codex_apps"

// unconfiguredMCPServers maps each server that Codex adds to the configured
// ones to the ID of its plugin. The ID is empty for a server without a plugin.
type unconfiguredMCPServers map[string]string

// ValidateMCPServerSelection checks the effective names before admitting a worker.
func (b *Backend) ValidateMCPServerSelection(ctx context.Context, repository string, selected []string) error {
	if repository != "" {
		var err error
		repository, err = filepath.Abs(repository)
		if err == nil {
			repository, err = filepath.EvalSymlinks(repository)
		}
		if err != nil {
			return fmt.Errorf("resolve repository: %w", err)
		}
	}

	ctx, cancel := context.WithTimeout(ctx, worker.StartupTimeout)
	defer cancel()
	configured, unconfigured, err := listMCPServers(ctx, b.Binary, repository)
	if err != nil {
		return err
	}
	return validateMCPServerNames(configured, unconfigured, selected)
}

// listMCPServers asks an App Server of its own, so that no server started for
// the answer stays next to a worker. Codex names the servers it adds only for
// a thread. This one never runs a turn, and its configured servers are off.
func listMCPServers(ctx context.Context, binary, repository string) (mcpServerNames, unconfiguredMCPServers, error) {
	session, err := openAppServer(ctx, binary, repository, nil, nil)
	if err != nil {
		return nil, nil, err
	}
	defer session.Close()
	if err := session.initialize(ctx); err != nil {
		return nil, nil, privateRPCError("initialize", err)
	}

	var current struct {
		Config *struct {
			MCPServers mcpServerNames `json:"mcp_servers"`
		} `json:"config"`
	}
	params := make(map[string]any)
	// Without a repository only the user's configuration counts, so the
	// thread starts outside of any project.
	directory := os.TempDir()
	if repository != "" {
		directory = repository
		params["cwd"] = repository
	}
	if err := session.readMCPConfig(ctx, params, &current); err != nil {
		return nil, nil, err
	}
	if current.Config == nil {
		return nil, nil, errMissingMCPConfig
	}
	configured := current.Config.MCPServers

	off := mcpServerSelection{configured: make(map[string]bool, len(configured)), apps: true}
	for name := range configured {
		off.configured[name] = false
	}
	config := make(map[string]any)
	off.apply(config)
	options := map[string]any{"cwd": directory, "sandbox": ReadOnly, "approvalPolicy": "never", "ephemeral": true, "config": config}
	var started struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := session.call(ctx, "thread/start", options, &started, nil); err != nil {
		return nil, nil, fmt.Errorf("list Codex MCP servers: %w", privateRPCError("thread/start", err))
	}

	unconfigured := make(unconfiguredMCPServers)
	err = session.eachMCPServer(ctx, started.Thread.ID, func(server mcpServerStatus) error {
		if _, ok := configured[server.Name]; !ok {
			unconfigured[server.Name] = server.PluginID
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return configured, unconfigured, nil
}

var errMissingMCPConfig = errors.New("Codex did not return the effective configuration for MCP server selection")

func (s *Session) readMCPConfig(ctx context.Context, params map[string]any, current any) error {
	if err := s.call(ctx, "config/read", params, current, nil); err != nil {
		return fmt.Errorf("read Codex configuration for MCP server selection: %w", privateRPCError("config/read", err))
	}
	return nil
}

// mcpServerSelection turns every known server on or off, each where Codex
// looks for it.
type mcpServerSelection struct {
	configured map[string]bool
	plugins    map[string]map[string]bool
	apps       bool
}

func (s *Session) selectMCPServers(ctx context.Context, unconfigured unconfiguredMCPServers, selected []string) (string, *mcpServerSelection, error) {
	var current struct {
		Config *struct {
			Projects   configuredProjects `json:"projects"`
			MCPServers mcpServerNames     `json:"mcp_servers"`
		} `json:"config"`
		Layers []struct {
			Name   struct{ Type string }
			Config struct {
				MCPServers mcpServerNames `json:"mcp_servers"`
			}
		} `json:"layers"`
	}
	params := map[string]any{"cwd": s.checkout, "includeLayers": true}
	if err := s.readMCPConfig(ctx, params, &current); err != nil {
		return "", nil, err
	}
	if current.Config == nil {
		return "", nil, errMissingMCPConfig
	}
	project, err := s.trustOverride(ctx, current.Config.Projects)
	if err != nil {
		return "", nil, err
	}

	effective := current.Config.MCPServers
	if err := validateMCPServerNames(effective, unconfigured, selected); err != nil {
		return "", nil, err
	}

	configured := make(mcpServerNames, len(effective))
	maps.Copy(configured, effective)
	// The thread's trust override can activate project layers omitted from
	// the effective config returned by config/read. Disable those servers too.
	if project != "" {
		for _, layer := range current.Layers {
			if layer.Name.Type == "project" {
				maps.Copy(configured, layer.Config.MCPServers)
			}
		}
	}
	selection := &mcpServerSelection{configured: make(map[string]bool, len(configured)), plugins: make(map[string]map[string]bool)}
	for name := range configured {
		selection.configured[name] = slices.Contains(selected, name)
	}
	for name, plugin := range unconfigured {
		if _, ok := configured[name]; ok {
			// The name meant another server when it was listed.
			if slices.Contains(selected, name) {
				return "", nil, fmt.Errorf("Codex MCP server %q is ambiguous: the project configuration defines a server with the name of one that Codex or a plugin adds", name)
			}
			continue
		}
		if plugin == "" {
			// A configured server can have the name of the built-in one.
			// Then the name means that server, and the built-in one stays off.
			if name == codexAppsServer {
				selection.apps = slices.Contains(selected, name)
			}
			continue
		}
		if selection.plugins[plugin] == nil {
			selection.plugins[plugin] = make(map[string]bool)
		}
		selection.plugins[plugin][name] = slices.Contains(selected, name)
	}
	return project, selection, nil
}

func validateMCPServerNames(configured mcpServerNames, unconfigured unconfiguredMCPServers, selected []string) error {
	available := slices.AppendSeq(slices.Collect(maps.Keys(configured)), maps.Keys(unconfigured))
	slices.Sort(available)
	available = slices.Compact(available)
	for _, name := range selected {
		if !slices.Contains(available, name) {
			names := "(none)"
			if len(available) > 0 {
				names = fmt.Sprintf("%q", available)
			}
			return fmt.Errorf("unknown Codex MCP server %q; available names: %s", name, names)
		}
	}
	return nil
}

func (m *mcpServerSelection) apply(config map[string]any) {
	config["features.apps"] = m.apps
	if len(m.configured) > 0 {
		config["mcp_servers"] = enabledMCPServers(m.configured)
	}
	if len(m.plugins) > 0 {
		plugins := make(map[string]any, len(m.plugins))
		for id, servers := range m.plugins {
			plugins[id] = map[string]any{"mcp_servers": enabledMCPServers(servers)}
		}
		config["plugins"] = plugins
	}
}

func enabledMCPServers(servers map[string]bool) map[string]any {
	settings := make(map[string]any, len(servers))
	for name, enabled := range servers {
		settings[name] = map[string]bool{"enabled": enabled}
	}
	return settings
}

type mcpServerStatus struct {
	Name          string `json:"name"`
	PluginID      string `json:"pluginId"`
	RuntimeStatus string `json:"runtimeStatus"`
}

// verifyMCPServerSelection requires that exactly the selected servers are on.
func (s *Session) verifyMCPServerSelection(ctx context.Context, thread string, selected []string) error {
	enabled := make(mcpServerNames, len(selected))
	err := s.eachMCPServer(ctx, thread, func(server mcpServerStatus) error {
		if server.RuntimeStatus == "disabled" {
			return nil
		}
		if slices.Contains(selected, server.Name) {
			// Without a status Codex has not confirmed the server.
			if server.RuntimeStatus != "" {
				enabled[server.Name] = struct{}{}
			}
			return nil
		}
		plugin := "plugin"
		if server.PluginID != "" {
			plugin = fmt.Sprintf("plugin %q", server.PluginID)
		}
		return fmt.Errorf("Codex MCP server %q stays active outside the selection (%s, managed configuration, or a change during start)", server.Name, plugin)
	})
	if err != nil {
		return err
	}
	for _, name := range selected {
		if _, ok := enabled[name]; !ok {
			return fmt.Errorf("selected Codex MCP server %q is not available in the worker's thread (managed configuration, or a change during start)", name)
		}
	}
	return nil
}

func (s *Session) eachMCPServer(ctx context.Context, thread string, visit func(mcpServerStatus) error) error {
	const method = "mcpServerStatus/list"
	params := map[string]string{"threadId": thread, "detail": "toolsAndAuthOnly"}
	for {
		var page struct {
			Data       []mcpServerStatus `json:"data"`
			NextCursor string            `json:"nextCursor"`
		}
		if err := s.call(ctx, method, params, &page, nil); err != nil {
			return privateRPCError(method, err)
		}
		if page.Data == nil {
			return fmt.Errorf("%s: Codex did not return the MCP servers", method)
		}
		for _, server := range page.Data {
			if err := visit(server); err != nil {
				return err
			}
		}
		if page.NextCursor == "" {
			return nil
		}
		params["cursor"] = page.NextCursor
	}
}

// App Server errors can include the source line of a configuration error
// or details from a server's command. Keep the failing RPC, its code and
// the fixed part of a recognized configuration error.
func privateRPCError(method string, err error) error {
	var rejection *rpcError
	if !errors.As(err, &rejection) {
		return err
	}
	reason := fmt.Sprintf("Codex App Server returned JSON-RPC error %d", rejection.Code)
	if method == "config/read" {
		category, _, _ := strings.Cut(rejection.Message, ":")
		switch category {
		case "failed to read configuration layers", "invalid configuration",
			"failed to serialize configuration", "failed to deserialize configuration":
			reason = fmt.Sprintf("%s (Codex JSON-RPC error %d)", category, rejection.Code)
		}
	}
	return fmt.Errorf("%s: %w", method, &rpcError{Code: rejection.Code, Message: reason})
}
