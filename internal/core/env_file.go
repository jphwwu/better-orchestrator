package core

import (
	"fmt"
	"path/filepath"
	"slices"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// A writer's env file (env_file) and localhost ports (allow_localhost) let
// the commands the service runs itself reach a local test database: the
// check, and the host sandbox runs of Claude Code and OpenCode. The service
// checks the file's path at start, records only the path and reads the file
// at each command (sandbox.LoadEnvFile). A coordinating agent may set both
// without a confirmation in the TUI; the path rules limit the file instead.

// resolveEnvFile checks the env file a start names and returns it resolved,
// or "" when the start names none.
func (s *Service) resolveEnvFile(path *string) (string, error) {
	if path == nil || *path == "" {
		return "", nil
	}
	rules := sandbox.EnvFileRules{StateDirectories: s.stateDirectories()}
	if s.stateDir != "" {
		if state, err := filepath.Abs(s.stateDir); err == nil {
			rules.Refused = append(rules.Refused, sandbox.RefusedDirectory{
				Path: filepath.Join(state, "worktrees"), Reason: "it is inside a writing worker's worktree, which the worker can write",
			})
		}
	}
	return sandbox.ResolveEnvFile(*path, rules)
}

// normalizeLocalhostPorts refuses a port outside 1 to 65535 and drops
// repeated ports, keeping the order.
func normalizeLocalhostPorts(ports []int) ([]int, error) {
	if ports == nil {
		return nil, nil
	}
	normalized := []int{}
	for _, port := range ports {
		if !sandbox.ValidLocalhostPort(port) {
			return nil, fmt.Errorf("allow_localhost port %d is outside 1 to 65535", port)
		}
		if !slices.Contains(normalized, port) {
			normalized = append(normalized, port)
		}
	}
	if len(normalized) == 0 {
		return nil, nil
	}
	return normalized, nil
}
