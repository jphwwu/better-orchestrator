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
		"start_worker":           "8ccc4f88380cf44e24204301343e0c4672f408affce53ed143ac412ccb6669e6",
		"preview_worker_start":   "31887403530a144fdf9daec7e4aca430ba125ce121765a801c8f64e8e990232f",
		"save_worker_profile":    "cc0add2a4ebc74599cfa4dd70724e3a5e2448881c781ab1c4034191e9b5b1b8a",
		"edit_worker_profile":    "cc0add2a4ebc74599cfa4dd70724e3a5e2448881c781ab1c4034191e9b5b1b8a",
		"inspect_worker_profile": "fcb14505ac395e4c55ae381b04c6b4d2431fd700350edf08b7374e45c757d007",
		"list_worker_profiles":   "66ab8ed42a299808a964d5246b4bfab9e6f7dd1683d2eb29c40ba6a8f9b30dc1",
		"remove_worker_profile":  "fcb14505ac395e4c55ae381b04c6b4d2431fd700350edf08b7374e45c757d007",
		"restart_request":        "d3a41412729c401f8aacf2ceb7e37657503fa96e020f822253a0d2d71baf3706",
		"list_workers":           "46ef9b8de45f8e8b3ea2cfade589bf35c81be07d189b649da98d7a7e33c75e3d",
		"request_status":         "5f59d614332d37b310fa340adb2ceed1685a647de604e791420710fe1c26e6d9",
		"wait_for_reply":         "17bb124ae15b5e6da9ddac364ea0e846ff5fcf076f0dbb2a23a5ccc1339377d4",
		"ack_delivery":           "5d05bf1120e47c5a9b1064170c0065843cd55d1ca05bee9a4b4881746cfa39a4",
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
