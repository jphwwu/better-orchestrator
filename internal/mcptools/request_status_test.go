package mcptools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestRequestStatusToolsDescribeAndHonorToolGroupOptIn(t *testing.T) {
	dir := t.TempDir()
	record := `{"worker":{"id":"worker_old","role":"read-only","model":"fixture","effort":"high"},
		"request":{"worker_id":"worker_old","request_id":"request_old","status":"completed","reply":"Done.",
		"tool_groups":[{"kind":"exec","call":"go test","status":"completed","output":"TEST OUTPUT","exit_code":0}],
		"review_history":[{"status":"findings","findings":[{"message":"ARCHIVED FINDING"}]}]}}`
	if err := os.WriteFile(filepath.Join(dir, "request_old.json"), []byte(record), 0600); err != nil {
		t.Fatal(err)
	}
	writer := strings.NewReplacer("worker_old", "worker_writer", "request_old", "request_writer",
		`"role":"read-only"`, `"role":"writing","closed":true,"worktree_removed":true,"worktree":{}`,
		`"status":"completed","reply"`, `"status":"completed","commits":0,"uncommitted":true,"reply"`).Replace(record)
	if err := os.WriteFile(filepath.Join(dir, "request_writer.json"), []byte(writer), 0600); err != nil {
		t.Fatal(err)
	}
	service, err := core.NewService(t.Context(), dir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	server, err := newServer(InProcess{Service: service}, nil, nil).Connect(t.Context(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "status-fixture", Version: "1"}, nil).Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	for _, toolName := range []string{"request_status", "wait_for_reply"} {
		t.Run(toolName, func(t *testing.T) {
			for tool, err := range client.Tools(t.Context(), nil) {
				if err != nil {
					t.Fatal(err)
				}
				if tool.Name != toolName {
					continue
				}

				schema, err := json.Marshal(tool.InputSchema)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(tool.Description, "summaries by default") || !strings.Contains(tool.Description, "include_tool_groups") ||
					!strings.Contains(string(schema), "Include full tool groups with output and complete review history") {
					t.Fatalf("description = %q, input schema = %s", tool.Description, schema)
				}
			}

			for _, id := range []string{"request_old", "request_writer"} {
				for _, include := range []bool{false, true} {
					input := map[string]any{"request_id": id, "include_tool_groups": include}
					result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: toolName, Arguments: input})
					if err != nil || result.IsError {
						t.Fatalf("MCP request with include_tool_groups = %t: %+v, %v", include, result, err)
					}

					data, err := json.Marshal(result.StructuredContent)
					if err != nil {
						t.Fatal(err)
					}
					content := string(data)
					if !strings.Contains(content, `"model":"fixture"`) ||
						strings.Contains(content, "TEST OUTPUT") != include ||
						strings.Contains(content, "ARCHIVED FINDING") != include ||
						strings.Contains(content, `"commits":0`) != (id == "request_writer") ||
						strings.Contains(content, `"uncommitted":true`) != (id == "request_writer") {
						t.Fatalf("result with include_tool_groups = %t: %s", include, content)
					}
				}
			}
		})
	}
}
