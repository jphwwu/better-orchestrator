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
		"review_request":         "6506e71f9a0514d65b65d124503daddbadffa63fb7f32ea8508c3463353f1566",
		"request_changes":        "eb5233b4fad676d65ae33c7311affb4d5165fe575e62225220845e6c3e5371f8",
		"start_worker":           "b07e83dfc77d27b4f0d573d5c817cbc9db9f7878514a6dbf14ba23a6c3d3f36b",
		"preview_worker_start":   "c2b9ee721359d3f3ebd917cf9b99e8971d4614fe73192c9eabfdf05d1581ee64",
		"save_worker_profile":    "cc0add2a4ebc74599cfa4dd70724e3a5e2448881c781ab1c4034191e9b5b1b8a",
		"edit_worker_profile":    "cc0add2a4ebc74599cfa4dd70724e3a5e2448881c781ab1c4034191e9b5b1b8a",
		"inspect_worker_profile": "fcb14505ac395e4c55ae381b04c6b4d2431fd700350edf08b7374e45c757d007",
		"list_worker_profiles":   "66ab8ed42a299808a964d5246b4bfab9e6f7dd1683d2eb29c40ba6a8f9b30dc1",
		"remove_worker_profile":  "fcb14505ac395e4c55ae381b04c6b4d2431fd700350edf08b7374e45c757d007",
		"restart_request":        "d3a41412729c401f8aacf2ceb7e37657503fa96e020f822253a0d2d71baf3706",
		"list_workers":           "ec919fa20adb2c9da2bf66752eec5d69f984b4310d25ebe40cb68b7779d4d8c6",
		"request_status":         "23ef232cc1d6460d4f2cd6adc0b31c6c4748d8ba15ef68c9594e0d24a1d33d08",
		"wait_for_reply":         "202213d0f0b4c22c5047dc84dfda648ac5ed49cde632d2f66adbf3c401cf25c0",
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
