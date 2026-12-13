package mcptools

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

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

	// Fingerprints of both schemas as advertised at 7452862.
	expected := map[string]string{
		"start_worker":           "76d0d513f3989cc531f1e386dfa45ae09ea2666197f15039a56d228964121361",
		"preview_worker_start":   "5cdbb23c2fc84071154fa554d35b85b5d6e7176fed61aeb7365b337bfad270b4",
		"save_worker_profile":    "ee49fe4e9aa0fe595d6efc0d35c3246e34b3016e24498000ea5cae395221e26b",
		"edit_worker_profile":    "ee49fe4e9aa0fe595d6efc0d35c3246e34b3016e24498000ea5cae395221e26b",
		"inspect_worker_profile": "cb241876c0ebe38835331def6b1e8f2c0cb3a88bdb22c86dc5381bd44396acd3",
		"list_worker_profiles":   "74fd6b85be6209fc371977190dea66f81ff15e2518a61a65ab3fc847e09b4da8",
		"remove_worker_profile":  "cb241876c0ebe38835331def6b1e8f2c0cb3a88bdb22c86dc5381bd44396acd3",
		"restart_request":        "59722f3d11cba0ccd2ba24acbf6787e0e1a562a36519a17676dddd362c6a55ba",
		"list_workers":           "0ae7259bf083c08af4a3b045d633ed07c9d13a84f600e1f6b64a482edca7d7ad",
		"request_status":         "d362a8251f226206a76560f7a26c33d5b89e867a4401ede0b0e68e569a0e027a",
		"wait_for_reply":         "abae5005f15bc97162288a4962be83b5eafbc14196ced99ce86771afa5787b42",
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
