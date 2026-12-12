package mcptools

import (
	"context"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type closedListCoordinator struct {
	Coordinator
	all   bool
	run   string
	calls int
}

func (c *closedListCoordinator) List(context.Context, bool) (core.WorkerList, error) {
	return core.WorkerList{Workers: []core.Worker{{ID: "open"}}}, nil
}

func (c *closedListCoordinator) ListClosedWorkers(_ context.Context, all bool, run string) (core.WorkerList, error) {
	c.all, c.run = all, run
	c.calls++
	return core.WorkerList{Workers: []core.Worker{{ID: "closed"}}, Omitted: 3}, nil
}

func TestMCPListWorkersPassesClosedFiltersAndReturnsOmittedCount(t *testing.T) {
	coordinator := &closedListCoordinator{}
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	host, err := newServer(coordinator, nil, nil).Connect(t.Context(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()

	client, err := mcp.NewClient(&mcp.Implementation{Name: "closed-list-fixture", Version: "1"}, nil).Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	result, err := client.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "list_workers", Arguments: map[string]any{"closed": true, "all": true, "run_label": "Release audit"},
	})
	if err != nil || result.IsError || coordinator.calls != 1 || !coordinator.all || coordinator.run != "Release audit" {
		t.Fatalf("list_workers = %+v, %v; closed calls = %d, all = %t, run = %q", result, err, coordinator.calls, coordinator.all, coordinator.run)
	}
	data, ok := result.StructuredContent.(map[string]any)
	if !ok || data["omitted"] != float64(3) {
		t.Errorf("closed list structured result = %#v, want omitted count 3", result.StructuredContent)
	}

	result, err = client.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_workers"})
	if err != nil || result.IsError || coordinator.calls != 1 {
		t.Fatalf("ordinary list_workers = %+v, %v; closed calls = %d, want 1", result, err, coordinator.calls)
	}
}
