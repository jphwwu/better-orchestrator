package mcptools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type runningCoordinator struct{ Coordinator }

func (runningCoordinator) Wait(ctx context.Context, _ string, _ bool) (core.CoordinatorRequest, error) {
	<-ctx.Done()
	return core.CoordinatorRequest{}, ctx.Err()
}

func (runningCoordinator) WaitFirst(ctx context.Context, _ []string, _ bool, _ *time.Duration, _ string) (core.CoordinatorRequest, error) {
	<-ctx.Done()
	return core.CoordinatorRequest{}, ctx.Err()
}

func (runningCoordinator) Status(context.Context, string, bool) (core.CoordinatorRequest, error) {
	return core.CoordinatorRequest{Status: "working"}, nil
}

func TestWaitForReplyTimeoutReturnsTheStatusOfTheRunningRequest(t *testing.T) {
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	server, err := newServer(runningCoordinator{}, nil, nil).Connect(t.Context(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "wait-fixture", Version: "1"}, nil).Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	for tool, err := range client.Tools(t.Context(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		if tool.Name != "wait_for_reply" {
			continue
		}
		schema, _ := json.Marshal(tool.InputSchema)
		if !strings.Contains(string(schema), "timeout_seconds") || !strings.Contains(string(schema), "request_id") ||
			!strings.Contains(tool.Description, "timeout_seconds") {
			t.Fatalf("description = %q, schema = %s", tool.Description, schema)
		}
	}

	result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "wait_for_reply", Arguments: map[string]any{"request_id": "request_1", "timeout_seconds": 1}})
	if err != nil || result.IsError {
		t.Fatalf("timed out wait: %+v, %v", result, err)
	}
	data, _ := json.Marshal(result.StructuredContent)
	if !strings.Contains(string(data), `"wait_timed_out":true`) || !strings.Contains(string(data), `"status":"working"`) {
		t.Fatalf("result = %s", data)
	}

	result, err = client.CallTool(t.Context(), &mcp.CallToolParams{Name: "wait_for_reply", Arguments: map[string]any{"request_id": "request_1", "timeout_seconds": 9223372036}})
	if err == nil && !result.IsError {
		t.Fatalf("a timeout above one day was accepted: %+v", result)
	}
}
