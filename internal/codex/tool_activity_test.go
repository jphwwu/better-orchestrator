package codex

import (
	"encoding/json"
	"testing"
)

func TestCommandExecutionKeepsTheWholeShellExpression(t *testing.T) {
	var item toolItem
	err := json.Unmarshal([]byte(`{"id":"exec","type":"commandExecution","command":"go test || true","commandActions":[{"command":"go test"}],"cwd":"/repo","status":"completed","exitCode":0}`), &item)
	if err != nil {
		t.Fatal(err)
	}
	update, ok := item.update("turn", true)
	if !ok || update.Kind != "exec" || update.FullCommand != "go test || true" || update.Call != "go test" || update.Activity != "Running go test" || update.Directory != "/repo" {
		t.Fatalf("tool update = %+v", update)
	}
}

func TestMCPToolCallNamesItsServer(t *testing.T) {
	var item toolItem
	err := json.Unmarshal([]byte(`{"id":"mcp","type":"mcpToolCall","server":"docs","tool":"search","arguments":{"q":"x"},"status":"failed"}`), &item)
	if err != nil {
		t.Fatal(err)
	}
	update, ok := item.update("turn", true)
	if !ok || update.Kind != "MCP tool" || update.MCPServer != "docs" {
		t.Fatalf("tool update = %+v", update)
	}

	item = toolItem{ID: "exec", Type: "commandExecution", Command: "ls", Server: "ignored"}
	if update, _ := item.update("turn", true); update.MCPServer != "" {
		t.Fatalf("an exec step names MCP server %q", update.MCPServer)
	}
}
