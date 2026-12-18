package core

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestStepSummaryCountsMCPCallsPerServer(t *testing.T) {
	status := RequestStatus{
		RequestWorkerStatus: RequestWorkerStatus{StartAccess: worker.StartAccess{MCPServers: []string{"docs", "unused"}}},
		Request: Request{ToolGroups: []ToolGroup{
			{Kind: "MCP tool", MCPServer: "docs", Call: "docs/search", Status: completed},
			{Kind: "MCP tool", MCPServer: "docs", Call: "docs/fetch", Status: failed},
			{Kind: "MCP tool", MCPServer: "extra", Call: "extra/run", Status: completed},
			{Kind: "exec", Call: "ls", Status: completed},
		}},
	}

	got := status.CoordinatorResult(false).StepSummary.MCPServers
	want := []MCPServerUse{{Server: "docs", Calls: 2, Failed: 1}, {Server: "unused"}, {Server: "extra", Calls: 1}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("MCP usage = %+v, want %+v", got, want)
	}

	var wire struct {
		StepSummary struct {
			MCPServers []map[string]any `json:"mcp_servers"`
		} `json:"step_summary"`
	}
	if err := json.Unmarshal(mustJSON(t, status.CoordinatorResult(false)), &wire); err != nil {
		t.Fatal(err)
	}
	unused := wire.StepSummary.MCPServers[1]
	if unused["server"] != "unused" || unused["calls"] != float64(0) || unused["failed"] != float64(0) {
		t.Fatalf("a selected server without a call must show 0 calls and 0 failed: %v", unused)
	}
}

func TestStepSummaryHasNoMCPServersWithoutSelectionOrCalls(t *testing.T) {
	status := RequestStatus{Request: Request{ToolGroups: []ToolGroup{{Kind: "exec", Call: "ls", Status: completed}}}}
	if got := status.CoordinatorResult(false).StepSummary.MCPServers; got != nil {
		t.Fatalf("MCP usage = %+v, want none", got)
	}
}

func TestRecordedToolStepKeepsItsMCPServer(t *testing.T) {
	f, _ := startChangesFixture(t)
	f.req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: "call", Kind: "MCP tool", MCPServer: "docs", Call: "docs/search", Status: "running"})
	f.req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: "call", Status: failed})

	status, err := f.service.Status(f.receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	want := []MCPServerUse{{Server: "docs", Calls: 1, Failed: 1}}
	if got := status.CoordinatorResult(false).StepSummary.MCPServers; !reflect.DeepEqual(got, want) {
		t.Fatalf("MCP usage = %+v, want %+v", got, want)
	}
}
