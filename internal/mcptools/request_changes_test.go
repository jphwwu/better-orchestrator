package mcptools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestRequestChangesBelongToTheirMCPConnection(t *testing.T) {
	const record = `{"worker":{"id":"worker_old","role":"read-only","closed":true},"request":{"worker_id":"worker_old","request_id":"request_old","status":"completed","review":{"status":"clean","writer_request_id":"request_old","reviewer_request_id":"request_review"},"tool_groups":[{"turn_id":"turn","item_id":"shell","kind":"exec","call":"go test","status":"completed","exit_code":0}]}}`
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "request_old.json"), []byte(record), 0600); err != nil {
		t.Fatal(err)
	}

	call := func(dir string, params *mcp.CallToolParams) *mcp.CallToolResult {
		t.Helper()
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

		result, err := caller.CallTool(ctx, params)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}

	inspect := &mcp.CallToolParams{Name: "request_changes", Arguments: map[string]any{"request_id": "request_old"}}
	result := call(dir, inspect)
	if result.IsError {
		t.Fatalf("owner inspection failed: %+v", result.Content)
	}
	data, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var review core.RequestChanges
	if err = json.Unmarshal(data, &review); err != nil {
		t.Fatal(err)
	}
	if review.RequestID != "request_old" || review.WorkerID != "worker_old" || review.Test == nil || review.Test.Result != "passed" ||
		review.Test.Match != "unverified" || review.Worktree.Unavailable != "No assigned worktree" ||
		review.Review == nil || review.Review.Status != "clean" || review.Review.ReviewerRequestID != "request_review" || review.ReviewMatch != "unverified" {
		t.Fatalf("structured historical result: %s", data)
	}
	if !call(t.TempDir(), inspect).IsError {
		t.Fatal("another MCP connection inspected the owner's request")
	}

	freshReview := &mcp.CallToolParams{Name: "review_request", Arguments: map[string]any{
		"request_id": "request_old", "reviewer": map[string]any{"runtime": "claude-code"},
	}}
	for _, tt := range []struct {
		dir, message string
	}{
		{dir, "review requires an available writing worktree"},
		{t.TempDir(), core.ErrRequestNotFound.Error()},
	} {
		result := call(tt.dir, freshReview)
		if !result.IsError || len(result.Content) != 1 {
			t.Fatalf("unexpected explicit review result: %+v", result)
		}
		if content, ok := result.Content[0].(*mcp.TextContent); !ok || content.Text != tt.message {
			t.Fatalf("explicit review response: %+v, want %q", result.Content[0], tt.message)
		}
	}
}
