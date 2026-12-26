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
		"review_request":         "5b3ce3c89b5b51d1f5f3ae596d04dde421c6a7d3057acbc7536340a6e3cd87aa",
		"request_changes":        "b7174ddd871eb39af4cd244df119b96e3458df68d4045fed72a23e3f9d9eea4d",
		"start_worker":           "0c7560bba33e54b2dec946cee3438a49f40e0945d8f6da40688c4fa75203311c",
		"preview_worker_start":   "53f3de29d9d290381705d5e38ea2159de9c231d550443b0b99469583e30adc00",
		"save_worker_profile":    "cc0add2a4ebc74599cfa4dd70724e3a5e2448881c781ab1c4034191e9b5b1b8a",
		"edit_worker_profile":    "cc0add2a4ebc74599cfa4dd70724e3a5e2448881c781ab1c4034191e9b5b1b8a",
		"inspect_worker_profile": "fcb14505ac395e4c55ae381b04c6b4d2431fd700350edf08b7374e45c757d007",
		"list_worker_profiles":   "66ab8ed42a299808a964d5246b4bfab9e6f7dd1683d2eb29c40ba6a8f9b30dc1",
		"remove_worker_profile":  "fcb14505ac395e4c55ae381b04c6b4d2431fd700350edf08b7374e45c757d007",
		"restart_request":        "d3a41412729c401f8aacf2ceb7e37657503fa96e020f822253a0d2d71baf3706",
		"list_workers":           "03a28ff806b3b31d815da4021ede5a3ebd0dad95e16052619cea080165f06032",
		"request_status":         "4d80250fa49d7fa8720cecc142f1ca9af825980c49620b86f9937512d1be0afe",
		"wait_for_reply":         "f23267028524b0da9c0be14d135693a7ea8c77df2c125145a37572bcfe9d8187",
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
