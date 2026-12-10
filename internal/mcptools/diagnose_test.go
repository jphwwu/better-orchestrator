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

// diagnose_request gives what the service diagnoses, and an unknown request
// is an error.
func TestDiagnoseRequestAnswersWhatTheServiceDiagnoses(t *testing.T) {
	const record = `{"worker":{"id":"fixture","role":"read-only","runtime":"opencode","closed":true},"request":{"worker_id":"fixture","request_id":"request_fixture","status":"canceled","canceled_by":{"source":"coordinator","action":"cancel"},"runtime_record":{"kind":"export","error":"opencode session export timed out after 10s"}}}`
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "request_fixture.json"), []byte(record), 0600); err != nil {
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

	result, err := caller.CallTool(ctx, &mcp.CallToolParams{Name: "diagnose_request", Arguments: map[string]any{"request_id": "request_fixture"}})
	if err != nil || result.IsError {
		t.Fatalf("diagnose_request = %+v, %v", result, err)
	}
	data, _ := json.Marshal(result.StructuredContent)
	var got core.Diagnosis
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	want, err := service.Diagnose("request_fixture")
	if err != nil {
		t.Fatal(err)
	}
	wantJSON, _ := json.Marshal(want)
	gotJSON, _ := json.Marshal(got)
	if string(gotJSON) != string(wantJSON) || got.SessionRecord.Error != "opencode session export timed out after 10s" {
		t.Fatalf("diagnose_request = %s, want %s", gotJSON, wantJSON)
	}

	unknown, err := caller.CallTool(ctx, &mcp.CallToolParams{Name: "diagnose_request", Arguments: map[string]any{"request_id": "request_unknown"}})
	if err != nil || !unknown.IsError {
		t.Fatalf("diagnose_request of an unknown request = %+v, %v", unknown, err)
	}
}
