package mcptools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestThinkingIsAbsentFromMCPStatusAndWaitSchemasAndResults(t *testing.T) {
	const record = `{"worker":{"id":"worker_old","role":"read-only","closed":true},
		"request":{"worker_id":"worker_old","request_id":"request_old","status":"completed","reply":"Finished."},
		"thinking":[{"turn_id":"turn","item_id":"thought","text":"TUI-only provider reasoning"}]}`
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "request_old.json"), []byte(record), 0600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	service, err := core.NewService(ctx, dir, "", "")
	if err != nil {
		t.Fatal(err)
	}

	server, client := mcp.NewInMemoryTransports()
	host, err := newServer(InProcess{Service: service}, nil, nil).Connect(ctx, server, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	caller, err := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil).Connect(ctx, client, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer caller.Close()

	tools, err := caller.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, tool := range tools.Tools {
		if tool.Name != "request_status" && tool.Name != "wait_for_reply" {
			continue
		}
		checked++
		schema, err := json.Marshal(tool.OutputSchema)
		if err != nil || tool.OutputSchema == nil || strings.Contains(string(schema), `"thinking"`) {
			t.Fatalf("%s output schema = %s (%v)", tool.Name, schema, err)
		}

		result, err := caller.CallTool(ctx, &mcp.CallToolParams{
			Name: tool.Name, Arguments: map[string]any{"request_id": "request_old"},
		})
		if err != nil || result.IsError {
			t.Fatalf("%s = %+v (%v)", tool.Name, result, err)
		}

		body, err := json.Marshal(result)
		if err != nil || !strings.Contains(string(body), "Finished.") ||
			strings.Contains(string(body), "TUI-only provider reasoning") || strings.Contains(string(body), `"thinking"`) {
			t.Fatalf("%s result = %s (%v)", tool.Name, body, err)
		}
	}
	if checked != 2 {
		t.Fatalf("checked %d tool schemas, want 2", checked)
	}
}
