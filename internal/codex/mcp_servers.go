package codex

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// Only decode server names. The values can contain credentials.
type mcpServerNames map[string]struct{}

// ValidateMCPServerSelection checks the effective names before admitting a worker.
func (b *Backend) ValidateMCPServerSelection(ctx context.Context, repository string, selected []string) error {
	params := make(map[string]any)
	if repository != "" {
		var err error
		repository, err = filepath.Abs(repository)
		if err == nil {
			repository, err = filepath.EvalSymlinks(repository)
		}
		if err != nil {
			return fmt.Errorf("resolve repository: %w", err)
		}
		params["cwd"] = repository
	}

	ctx, cancel := context.WithTimeout(ctx, worker.StartupTimeout)
	defer cancel()
	session, err := openAppServer(ctx, b.Binary, repository, nil, nil)
	if err != nil {
		return err
	}
	defer session.Close()
	if err := session.initialize(ctx); err != nil {
		return privateRPCError("initialize", err)
	}

	var current struct {
		Config *struct {
			MCPServers mcpServerNames `json:"mcp_servers"`
		} `json:"config"`
	}
	if err := session.readMCPConfig(ctx, params, &current); err != nil {
		return err
	}
	if current.Config == nil {
		return errMissingMCPConfig
	}
	return validateMCPServerNames(current.Config.MCPServers, selected)
}

var errMissingMCPConfig = errors.New("Codex did not return the effective configuration for MCP server selection")

func (s *Session) readMCPConfig(ctx context.Context, params map[string]any, current any) error {
	if err := s.call(ctx, "config/read", params, current, nil); err != nil {
		return fmt.Errorf("read Codex configuration for MCP server selection: %w", privateRPCError("config/read", err))
	}
	return nil
}

func (s *Session) selectedMCPConfig(ctx context.Context, selected []string) (string, map[string]bool, error) {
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
	if err := validateMCPServerNames(effective, selected); err != nil {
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
	overrides := make(map[string]bool, len(configured))
	for name := range configured {
		overrides[name] = slices.Contains(selected, name)
	}
	return project, overrides, nil
}

func validateMCPServerNames(effective mcpServerNames, selected []string) error {
	for _, name := range selected {
		if _, ok := effective[name]; !ok {
			available := "(none)"
			if len(effective) > 0 {
				available = fmt.Sprintf("%q", slices.Sorted(maps.Keys(effective)))
			}
			return fmt.Errorf("unknown Codex MCP server %q; available names: %s", name, available)
		}
	}
	return nil
}

func applyMCPServerOverrides(config map[string]any, overrides map[string]bool) {
	servers, _ := config["mcp_servers"].(map[string]any)
	if servers == nil {
		servers = make(map[string]any, len(overrides))
		config["mcp_servers"] = servers
	}
	for name, enabled := range overrides {
		settings, _ := servers[name].(map[string]any)
		if settings == nil {
			settings = make(map[string]any, 1)
			servers[name] = settings
		}
		settings["enabled"] = enabled
	}
}

func (s *Session) verifyMCPServerSelection(ctx context.Context, thread string, selected []string) error {
	const method = "mcpServerStatus/list"
	params := map[string]string{"threadId": thread, "detail": "toolsAndAuthOnly"}
	for {
		var page struct {
			Data []struct {
				Name          string `json:"name"`
				PluginID      string `json:"pluginId"`
				RuntimeStatus string `json:"runtimeStatus"`
			} `json:"data"`
			NextCursor string `json:"nextCursor"`
		}
		if err := s.call(ctx, method, params, &page, nil); err != nil {
			return privateRPCError(method, err)
		}
		for _, server := range page.Data {
			if slices.Contains(selected, server.Name) || server.RuntimeStatus == "disabled" {
				continue
			}
			plugin := "plugin"
			if server.PluginID != "" {
				plugin = fmt.Sprintf("plugin %q", server.PluginID)
			}
			return fmt.Errorf("Codex MCP server %q stays active outside the selection (%s, managed configuration, or a change during start)", server.Name, plugin)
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
