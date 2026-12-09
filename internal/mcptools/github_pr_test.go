package mcptools

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGitHubPRToolsRespectSessionWorkers(t *testing.T) {
	dir := t.TempDir()
	record := `{"worker":{"id":"worker_old","role":"read-only","closed":true},"request":{"worker_id":"worker_old","request_id":"request_old","status":"completed"}}`
	if err := os.WriteFile(filepath.Join(dir, "request_old.json"), []byte(record), 0600); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name string
		dir  string
		owns bool
	}{
		{"owner", dir, true},
		{"other", t.TempDir(), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			service, err := core.NewService(ctx, tt.dir, "", "")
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

			inspection, err := caller.CallTool(ctx, &mcp.CallToolParams{
				Name: "worker_github_pr", Arguments: map[string]any{"worker_id": "worker_old", "refresh": true},
			})
			if err != nil || inspection.IsError == tt.owns {
				t.Fatalf("inspection = %+v, %v", inspection, err)
			}

			feedback, err := caller.CallTool(ctx, &mcp.CallToolParams{Name: "submit_github_feedback", Arguments: map[string]any{
				"worker_id": "worker_old", "pr": "org/repo#1", "head": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "finding_ids": []string{"fixture"},
			}})
			if err != nil || !feedback.IsError {
				t.Fatalf("feedback to an unavailable worker = %+v, %v", feedback, err)
			}
		})
	}
}
