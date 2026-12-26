package mcptools

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMCPProjectOnlyRefusesCodexBeforeStartAndPreview(t *testing.T) {
	for _, tool := range []string{"start_worker", "preview_worker_start"} {
		args := map[string]any{"runtime": "codex", "repository": t.TempDir(), "project_only": true}
		if tool == "start_worker" {
			args["task"] = "fixture"
		}
		result := callToolResult(t, tool, args)
		content, _ := json.Marshal(result.Content)
		if !result.IsError || !strings.Contains(string(content), "project_only") || !strings.Contains(string(content), "Codex") {
			t.Errorf("%s: %s", tool, content)
		}
	}
}
