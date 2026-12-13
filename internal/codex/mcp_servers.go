package codex

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Only decode server names. The values can contain credentials.
type mcpServerNames map[string]struct{}

func (s *Session) selectedMCPConfig(ctx context.Context, selected []string) (string, map[string]any, error) {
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
	if err := s.call(ctx, "config/read", params, &current, nil); err != nil {
		return "", nil, fmt.Errorf("read Codex configuration for MCP server selection: %w", privateRPCError("config/read", err))
	}
	if current.Config == nil {
		return "", nil, errors.New("Codex did not return the effective configuration for MCP server selection")
	}
	project, err := s.trustOverride(ctx, current.Config.Projects)
	if err != nil {
		return "", nil, err
	}

	effective := current.Config.MCPServers
	for _, name := range selected {
		if _, ok := effective[name]; !ok {
			available := "(none)"
			if len(effective) > 0 {
				available = fmt.Sprintf("%q", slices.Sorted(maps.Keys(effective)))
			}
			return "", nil, fmt.Errorf("unknown Codex MCP server %q; available names: %s", name, available)
		}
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
	overrides := make(map[string]any, len(configured))
	for _, name := range slices.Sorted(maps.Keys(configured)) {
		if name == "" || strings.Contains(name, ".") {
			return "", nil, fmt.Errorf("Codex MCP server %q cannot be overridden by a dotted configuration key", name)
		}
		overrides["mcp_servers."+name+".enabled"] = slices.Contains(selected, name)
	}
	return project, overrides, nil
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
