package core

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func mcpStatus(runtime Runtime, selected []string, groups ...ToolGroup) RequestStatus {
	return RequestStatus{
		RequestWorkerStatus: RequestWorkerStatus{Runtime: runtime, StartAccess: worker.StartAccess{MCPServers: selected}},
		Request:             Request{ToolGroups: groups},
	}
}

func counted(server string, calls, failed int) MCPServerUse {
	return MCPServerUse{Server: server, Attributable: true, Calls: &calls, Failed: &failed}
}

func TestStepSummaryCountsMCPCallsPerServer(t *testing.T) {
	t.Parallel()
	for _, runtime := range []Runtime{"", RuntimeCodex, RuntimeClaudeCode} {
		status := mcpStatus(runtime, []string{"docs", "unused"},
			ToolGroup{Kind: "MCP tool", MCPServer: "docs", Call: "docs/search", Status: completed},
			ToolGroup{Kind: "MCP tool", MCPServer: "docs", Call: "docs/fetch", Status: failed},
			ToolGroup{Kind: "MCP tool", MCPServer: "extra", Call: "extra/run", Status: completed},
			ToolGroup{Kind: "exec", Call: "ls", Status: completed},
		)

		got := status.CoordinatorResult(false).StepSummary.MCPServers
		want := []MCPServerUse{counted("docs", 2, 1), counted("unused", 0, 0), counted("extra", 1, 0)}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%q: MCP usage = %+v, want %+v", runtime, got, want)
		}
	}

	var wire struct {
		StepSummary struct {
			MCPServers []map[string]any `json:"mcp_servers"`
		} `json:"step_summary"`
	}
	status := mcpStatus(RuntimeCodex, []string{"unused"})
	if err := json.Unmarshal(mustJSON(t, status.CoordinatorResult(false)), &wire); err != nil {
		t.Fatal(err)
	}
	unused := wire.StepSummary.MCPServers[0]
	if unused["server"] != "unused" || unused["calls"] != float64(0) || unused["failed"] != float64(0) || unused["attributable"] != true {
		t.Fatalf("a selected server without a call must show 0 calls and 0 failed: %v", unused)
	}
}

func TestStepSummaryMarksSelectedServersNotAttributable(t *testing.T) {
	t.Parallel()
	openCodeCall := ToolGroup{Kind: "tool", Call: "docs_search", Status: completed}
	for _, test := range []struct {
		name   string
		status RequestStatus
		want   []MCPServerUse
	}{
		{"OpenCode", mcpStatus(RuntimeOpenCode, []string{"docs"}, openCodeCall),
			[]MCPServerUse{{Server: "docs", Reason: openCodeUnattributable}}},
		{"Copilot without a matching step", mcpStatus(RuntimeCopilot, []string{"docs"}, ToolGroup{Kind: "other", Call: "search", Status: completed}),
			[]MCPServerUse{{Server: "docs", Reason: copilotUnattributable}}},
		{"Copilot with a match", mcpStatus(RuntimeCopilot, []string{"docs", "unused"}, ToolGroup{Kind: "other", MCPServer: "docs", Call: "docs-search", Status: completed}),
			[]MCPServerUse{counted("docs", 1, 0), counted("unused", 0, 0)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := test.status.CoordinatorResult(false).StepSummary.MCPServers; !reflect.DeepEqual(got, test.want) {
				t.Fatalf("MCP usage = %+v, want %+v", got, test.want)
			}
		})
	}

	var wire struct {
		StepSummary struct {
			MCPServers []map[string]any `json:"mcp_servers"`
		} `json:"step_summary"`
	}
	if err := json.Unmarshal(mustJSON(t, mcpStatus(RuntimeOpenCode, []string{"docs"}).CoordinatorResult(false)), &wire); err != nil {
		t.Fatal(err)
	}
	if entry := wire.StepSummary.MCPServers[0]; entry["attributable"] != false || entry["reason"] == nil {
		t.Fatalf("entry = %v", entry)
	} else if _, has := entry["calls"]; has {
		t.Fatalf("a count that is not known must be absent, not 0: %v", entry)
	}
}

func TestStepSummaryHasNoMCPServersWithoutSelectionOrCalls(t *testing.T) {
	t.Parallel()
	status := mcpStatus(RuntimeCodex, nil, ToolGroup{Kind: "exec", Call: "ls", Status: completed})
	if got := status.CoordinatorResult(false).StepSummary.MCPServers; got != nil {
		t.Fatalf("MCP usage = %+v, want none", got)
	}
}

func TestRecordedToolStepKeepsItsMCPServer(t *testing.T) {
	t.Parallel()
	f, _ := startChangesFixture(t)
	f.req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: "call", Kind: "MCP tool", MCPServer: "docs", Call: "docs/search", Status: "running"})
	f.req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: "call", Status: failed})

	status, err := f.service.Status(f.receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	want := []MCPServerUse{counted("docs", 1, 1)}
	if got := status.CoordinatorResult(false).StepSummary.MCPServers; !reflect.DeepEqual(got, want) {
		t.Fatalf("MCP usage = %+v, want %+v", got, want)
	}
}
