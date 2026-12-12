package mcptools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSubmitRequestAcceptsARunLabelAndPreservesPerWorkerOutcomes(t *testing.T) {
	coordinator := &runSubmitCoordinator{}
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	server, err := newServer(coordinator, nil, nil).Connect(t.Context(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "run-submit-fixture", Version: "1"}, nil).Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	result := callProfileTool[core.RunSubmitResult](t, client, "submit_request", map[string]any{
		"run_label": "Release audit", "task": "Follow up.", "submission_id": "retry",
	})
	if input := coordinator.run; input.RunLabel != "Release audit" || input.Task != "Follow up." || input.SubmissionID != "retry" {
		t.Fatalf("submitted run = %+v", input)
	}
	if len(result.Entries) != 2 || result.Entries[0].Receipt == nil || result.Entries[1].Error != "worker was closed" {
		t.Fatalf("run result = %+v, want one receipt and one refusal", result)
	}

	response, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "submit_request", Arguments: map[string]any{
		"run_label": "Release audit", "worker_id": "worker_one", "task": "Follow up.",
	}})
	if err != nil || !response.IsError {
		t.Fatalf("submit_request accepted both targets: %+v, %v", response, err)
	}
	if text, ok := response.Content[0].(*mcp.TextContent); !ok || !strings.Contains(text.Text, "exclude each other") {
		t.Fatalf("submit_request did not explain conflicting targets: %+v", response.Content)
	}

	response, err = client.CallTool(t.Context(), &mcp.CallToolParams{Name: "submit_request", Arguments: map[string]any{
		"run_label": "Closed run", "task": "Follow up.",
	}})
	if err != nil || !response.IsError {
		t.Fatalf("submit_request accepted a run with no open workers: %+v, %v", response, err)
	}
	data, err := json.Marshal(response.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &result); err != nil || len(result.Entries) != 1 || !strings.Contains(result.Error, "1 closed") {
		t.Fatalf("closed run = %s, %v, want a refusal and a closed worker entry", data, err)
	}
}

type runSubmitCoordinator struct {
	Coordinator
	run core.SubmitInput
}

func (c *runSubmitCoordinator) Submit(context.Context, core.SubmitInput) (core.Receipt, error) {
	return core.Receipt{}, errors.New("submit_request routed a run to single-worker submit")
}

func (c *runSubmitCoordinator) SubmitRun(_ context.Context, input core.SubmitInput) (core.RunSubmitResult, error) {
	c.run = input
	closed := core.RunSubmitEntry{WorkerID: "worker_closed", Error: "worker was closed"}
	result := core.RunSubmitResult{RunLabel: input.RunLabel, ClosedWorkers: 1}
	if input.RunLabel == "Closed run" {
		result.Error = "no open worker in run (1 closed)"
		result.Entries = []core.RunSubmitEntry{closed}
	} else {
		result.Entries = []core.RunSubmitEntry{
			{WorkerID: "worker_one", Receipt: &core.Receipt{WorkerID: "worker_one", RequestID: "request_one", Runtime: core.RuntimeCodex}},
			closed,
		}
	}
	return result, nil
}
