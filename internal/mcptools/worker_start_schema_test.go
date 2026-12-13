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

	// Fingerprints of the input and output schemas, including mcp_servers.
	expected := map[string]string{
		"start_worker":           "483e515441a8a7a33f2d177eadb00f299bf58a305d226e08a30295674614e8f6",
		"preview_worker_start":   "ba5e16466aaedc0ef37fa45b6d385ce71aa6e8b722864c325390dfd737916d77",
		"save_worker_profile":    "eaa5b89c58f0d5388720c863cdf7fd39d9249050427551866cc0b77830e4c5ba",
		"edit_worker_profile":    "eaa5b89c58f0d5388720c863cdf7fd39d9249050427551866cc0b77830e4c5ba",
		"inspect_worker_profile": "0973b3014e5aea45933f13a5cd700e2315a898ce121f5758ec87dad14b6c13bb",
		"list_worker_profiles":   "a2d9ecdb546c75f358f2cc8b2d28cec7e1f597173c0bb93e05830c7cc0ae38cb",
		"remove_worker_profile":  "0973b3014e5aea45933f13a5cd700e2315a898ce121f5758ec87dad14b6c13bb",
		"restart_request":        "59722f3d11cba0ccd2ba24acbf6787e0e1a562a36519a17676dddd362c6a55ba",
		"list_workers":           "a7bfe38d14433379247d6427d6b5bb4665954422113bde655513b459767d539d",
		"request_status":         "13dbdf967bb67757bd461ccf36684049c7238f33244e486b77e7ad433e899eca",
		"wait_for_reply":         "50c7451c5f90ff2521ced4edac40b0b455c8328c9dc11dfa33b51fcdbe7afc86",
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
