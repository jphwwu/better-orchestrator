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

func TestStatusAndWaitToolsLimitTheTaskUnlessIncludeTaskIsSet(t *testing.T) {
	dir := t.TempDir()
	long := strings.Repeat("a", 400) + strings.Repeat("b", 400)
	records := map[string]string{"request_long": long, "request_short": "Short task."}
	sequences := map[string]int{"request_long": 1, "request_short": 2}
	for id, task := range records {
		record, err := json.Marshal(map[string]any{
			"worker":  map[string]any{"id": "worker_old", "role": "read-only", "model": "fixture", "effort": "high"},
			"request": map[string]any{"worker_id": "worker_old", "request_id": id, "sequence": sequences[id], "sender": "user", "status": "completed", "reply": "Done.", "task": task},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, id+".json"), record, 0600); err != nil {
			t.Fatal(err)
		}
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
	client, err := mcp.NewClient(&mcp.Implementation{Name: "task-fixture", Version: "1"}, nil).Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	call := func(tool, id string, include bool) core.CoordinatorRequest {
		t.Helper()
		result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: map[string]any{"request_id": id, "include_task": include}})
		if err != nil || result.IsError {
			t.Fatalf("%s include_task = %t: %+v, %v", tool, include, result, err)
		}
		data, _ := json.Marshal(result.StructuredContent)
		var request core.CoordinatorRequest
		if err := json.Unmarshal(data, &request); err != nil {
			t.Fatal(err)
		}
		return request
	}

	for _, tool := range []string{"request_status", "wait_for_reply"} {
		t.Run(tool, func(t *testing.T) {
			if got := call(tool, "request_long", false); got.Task != long[:500] || !got.TaskTruncated {
				t.Fatalf("default: %d characters, truncated %t", len(got.Task), got.TaskTruncated)
			}
			if got := call(tool, "request_long", true); got.Task != long || got.TaskTruncated {
				t.Fatalf("include_task: %d characters, truncated %t", len(got.Task), got.TaskTruncated)
			}
			if got := call(tool, "request_short", false); got.Task != "Short task." || got.TaskTruncated {
				t.Fatalf("short task: %q, truncated %t", got.Task, got.TaskTruncated)
			}
		})
	}
}
