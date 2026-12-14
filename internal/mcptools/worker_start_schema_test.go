package mcptools

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPPreviewAcceptsAnExplicitlyEmptyMCPServerSelection(t *testing.T) {
	preview := callTool[core.WorkerStartPreview](t, "preview_worker_start", map[string]any{"mcp_servers": []string{}})
	if preview.MCPServers == nil || len(preview.MCPServers) != 0 {
		t.Fatalf("preview MCP servers = %#v, want an explicit empty list", preview.MCPServers)
	}
}

func TestWorkerStartToolSchemasKeepTheirWireShape(t *testing.T) {
	server, client := mcp.NewInMemoryTransports()
	host, err := newServer(InProcess{}, nil, nil).Connect(t.Context(), server, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close() })
	caller, err := mcp.NewClient(&mcp.Implementation{Name: "schema-fixture", Version: "1"}, nil).Connect(t.Context(), client, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = caller.Close() })
	tools, err := caller.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	// Fingerprints of the input and output schemas, including worker options.
	expected := map[string]string{
		"start_worker":           "51dba76702737aac32d3069b09d3888d969fbeb684b2d5756859426cc07e3ad4",
		"preview_worker_start":   "4620ff85353c6c0bdb473ef36b83a9b108125576f9a562ec5d1fc28d366b1faa",
		"save_worker_profile":    "df92c5c269ac4a800d21567eac9fdd8722360ebfa98266f56454393754b7bfaa",
		"edit_worker_profile":    "df92c5c269ac4a800d21567eac9fdd8722360ebfa98266f56454393754b7bfaa",
		"inspect_worker_profile": "2cd340b4816e17ce4f3d999735de1b555aaa98be1efbd498756764d3c6190e6a",
		"list_worker_profiles":   "8e81a2e27caa56db5fae4f4ed843dd64783ab71fbfa1221e5a5404d44cbfd823",
		"remove_worker_profile":  "2cd340b4816e17ce4f3d999735de1b555aaa98be1efbd498756764d3c6190e6a",
		"restart_request":        "59722f3d11cba0ccd2ba24acbf6787e0e1a562a36519a17676dddd362c6a55ba",
		"list_workers":           "7df23fa9a871c615150b498b4666c860c4ff07512c49c3e1a831e60d5fc5ea5c",
		"request_status":         "7453c68bec7c0e4e929a70c8fc1c08cd730720caabfbd6a5d97f95a5bdd77ea3",
		"wait_for_reply":         "fc8d87a3a89fbf35888c9571434aec99a9c85652f0e46f7bab8d539f155e5217",
	}
	for _, tool := range tools.Tools {
		want, ok := expected[tool.Name]
		if !ok {
			continue
		}
		wire, err := json.Marshal([]any{tool.InputSchema, tool.OutputSchema})
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprintf("%x", sha256.Sum256(wire)); got != want {
			t.Errorf("%s schema fingerprint = %s, want %s", tool.Name, got, want)
		}
		delete(expected, tool.Name)
	}
	if len(expected) != 0 {
		t.Fatalf("tools missing: %v", expected)
	}
}
