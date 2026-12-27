package integration

import (
	"strings"
	"testing"
)

func TestCodexProjectAccessRefusesBeforeCreatingAWorker(t *testing.T) {
	h := newSessionFixture(t)
	mcp := connectMCP(h)
	for _, role := range []string{"read-only", "writing"} {
		for _, preview := range []bool{false, true} {
			tool := "start_worker"
			input := map[string]any{"runtime": "codex", "repository": h.repo, "role": role, "project_only": true}
			args := []string{"start", "--repo", h.repo, "--runtime", "codex", "--role", role, "--project-only", "--task", "blocked"}
			if preview {
				tool = "preview_worker_start"
				args = append(args, "--preview")
			} else {
				input["task"] = "blocked"
			}
			expectMCPRequestError(h, mcp, tool, input, "even for read-only workers")
			out, err := h.command(args...).CombinedOutput()
			if err == nil || !strings.Contains(string(out), "read boundary for Codex") || !strings.Contains(string(out), "separate account") {
				t.Errorf("CLI %s %s: %v, %s", tool, role, err, out)
			}
		}
	}
	if list := mcpJSON[map[string]any](h, mcp, "list_workers", map[string]any{}); len(list["workers"].([]any)) != 0 {
		t.Fatalf("unverified starts created workers: %v", list)
	}
}
