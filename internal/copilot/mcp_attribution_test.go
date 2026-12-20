package copilot

import (
	"encoding/json"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestImportedServerNamedByTheTitleOfAToolCall(t *testing.T) {
	imported := importedMCP{names: []string{"docs", "docs-extra", "alpha", "ctx", "ctx-docs"}}
	for title, want := range map[string]string{
		"docs-search":        "docs",
		"docs-extra-search":  "docs-extra",
		"alpha-fixture":      "alpha",
		"ctx-docs-search":    "ctx-docs",
		"ctx-search":         "ctx",
		"docs":               "",
		"search":             "",
		"other-docs-search":  "",
		gitToolTitle:         "",
		"git status":         "",
		"Creating hello.txt": "",
	} {
		if got := imported.serverOf(title); got != want {
			t.Errorf("title %q: server %q, want %q", title, got, want)
		}
	}
}

func TestCopilotStepsNameTheImportedServerOfTheirTitle(t *testing.T) {
	var seen []runtime.ToolUpdate
	session := &Session{sessionID: "s", imported: importedMCP{names: []string{"alpha"}}}
	turn := &turn{session: session, steps: steps{calls: map[string]*step{}}, req: worker.Request{
		ObserveTool: func(update runtime.ToolUpdate) { seen = append(seen, update) },
	}}
	send := func(update map[string]any) {
		t.Helper()
		data, err := json.Marshal(map[string]any{"sessionId": "s", "update": update})
		if err != nil {
			t.Fatal(err)
		}
		turn.update(data)
	}

	send(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "imported", "title": "alpha-fixture", "kind": "other", "status": "pending"})
	// Later updates carry no title; the step keeps its server.
	send(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "imported", "status": "completed"})
	send(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "git", "title": gitToolTitle, "kind": "other", "status": "pending",
		"rawInput": map[string]any{"command": "git status"}})
	send(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "read", "title": "Reading x", "kind": "read", "status": "pending"})

	servers := map[string]string{}
	for _, update := range seen {
		if update.MCPServer != "" {
			servers[update.ItemID] = update.MCPServer
		}
	}
	if len(servers) != 1 || servers["imported"] != "alpha" {
		t.Fatalf("servers by step = %v, want only the imported call attributed to alpha", servers)
	}
	last := seen[1]
	if last.ItemID != "imported" || last.Status != "completed" || last.MCPServer != "alpha" {
		t.Fatalf("the completing update = %+v, want server alpha", last)
	}
}
