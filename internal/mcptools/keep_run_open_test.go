package mcptools

// Acceptance cases of ticket 97: start_worker takes keep_run_open and refuses
// it where it would be ignored; the preview's schema does not offer it, and the
// worker list reports the run a worker keeps open.

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestStartWorkerToolRefusesKeepRunOpenWhereItWouldBeIgnored(t *testing.T) {
	for name, test := range map[string]struct {
		arguments map[string]any
		want      string
	}{
		"no run label": {map[string]any{"role": "writing"}, "keep_run_open requires a run_label"},
		// The harness hosts a shared service and sends no conversation.
		"no conversation": {map[string]any{"role": "writing", "run_label": "night"}, "keep_run_open requires a conversation ID"},
		"read-only":       {map[string]any{"run_label": "night"}, "keep_run_open applies only to writing workers"},
	} {
		t.Run(name, func(t *testing.T) {
			arguments := test.arguments
			arguments["keep_run_open"] = true
			arguments["repository"], arguments["task"], arguments["runtime"] = t.TempDir(), "Write.", "opencode"
			result := callToolResult(t, "start_worker", arguments)
			content, _ := json.Marshal(result.Content)
			if !result.IsError || !strings.Contains(string(content), test.want) {
				t.Fatalf("start_worker = %s, want %q", content, test.want)
			}
		})
	}
}

func TestKeepRunOpenAppearsInTheToolSchemas(t *testing.T) {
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

	found := 0
	for _, tool := range tools.Tools {
		var schema any
		var property string
		var want bool
		switch tool.Name {
		case "start_worker":
			schema, property, want = tool.InputSchema, `"keep_run_open":`, true
		case "preview_worker_start":
			schema, property, want = tool.InputSchema, `"keep_run_open":`, false
		case "list_workers":
			schema, property, want = tool.OutputSchema, `"keeps_run_open":`, true
		default:
			continue
		}
		found++
		wire, err := json.Marshal(schema)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(wire), property) != want {
			t.Errorf("%s offers %s = %t, want %t", tool.Name, property, !want, want)
		}
	}
	if found != 3 {
		t.Fatalf("found %d of 3 tools", found)
	}
}
