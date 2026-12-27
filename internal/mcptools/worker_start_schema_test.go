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
		"review_request":         "2b3b13acb1f56c73286796ccf64fa678557b5e6723573e035043dde79c31efa2",
		"request_changes":        "67d8cbed5dbdfc9eb65116e49583a8366321f86d4750b89214e2b3db6de060f9",
		"start_worker":           "b7a84f5521a1fb38f6d97586724e8f3a60d8b870bb4e6d21ad57715c90727aed",
		"preview_worker_start":   "da15d81ef3227b219da377fc755566e066a5af39deca09d58ce59aac5c3dbb7d",
		"save_worker_profile":    "cc0add2a4ebc74599cfa4dd70724e3a5e2448881c781ab1c4034191e9b5b1b8a",
		"edit_worker_profile":    "cc0add2a4ebc74599cfa4dd70724e3a5e2448881c781ab1c4034191e9b5b1b8a",
		"inspect_worker_profile": "fcb14505ac395e4c55ae381b04c6b4d2431fd700350edf08b7374e45c757d007",
		"list_worker_profiles":   "66ab8ed42a299808a964d5246b4bfab9e6f7dd1683d2eb29c40ba6a8f9b30dc1",
		"remove_worker_profile":  "fcb14505ac395e4c55ae381b04c6b4d2431fd700350edf08b7374e45c757d007",
		"restart_request":        "d3a41412729c401f8aacf2ceb7e37657503fa96e020f822253a0d2d71baf3706",
		"list_workers":           "1fd57dff4c113b6106c911001e3bb58bb54d8182503d968f900b03474e31773f",
		"request_status":         "a205efe43e586628b31519ed26b70aeff6dab47e6f529c018052a2aa96adb88e",
		"wait_for_reply":         "25badaddb9c62e75de04187576ab7ea66afc5bb8f13e9673c1ab3f9709b6e3a0",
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
