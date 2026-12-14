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
		"start_worker":           "2953cf09777362befa2d3764ae59d4092799b837e0db1c7577afb06fa16936cf",
		"preview_worker_start":   "7b1f1d7fd2734dd166cd53b56b8d92c528220aba8a780e5abd543fac93cfd13f",
		"save_worker_profile":    "9bc879a8efe88eb76642a54e4084de2d5d04a88d3610678cbc54e9968be401bf",
		"edit_worker_profile":    "9bc879a8efe88eb76642a54e4084de2d5d04a88d3610678cbc54e9968be401bf",
		"inspect_worker_profile": "dc4420e92757cd59301b11dcd7a0f713773066a61cc04194cf33bee761af22d5",
		"list_worker_profiles":   "173146a5a3e31bc7d68d270ac9ccf5f8e1ee9b205cf74d840aba063d1999bdd3",
		"remove_worker_profile":  "dc4420e92757cd59301b11dcd7a0f713773066a61cc04194cf33bee761af22d5",
		"restart_request":        "59722f3d11cba0ccd2ba24acbf6787e0e1a562a36519a17676dddd362c6a55ba",
		"list_workers":           "a6d2bc720eb4e324933a94c2a5b73f3213db7b91df7523707850382a9eb2fbee",
		"request_status":         "f7ca35a4220ca17eddd811ac434425e304537264aa66b1ce5ccbb294688ef480",
		"wait_for_reply":         "9a8b1d95242e0b1dbf48d132bb8ce4461317ea6cf59159df71f9fec27dc62417",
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
