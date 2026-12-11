package mcptools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestWaitForRunWorksInAPrivateSessionUnderItsSessionID(t *testing.T) {
	dir := t.TempDir()
	record, err := json.Marshal(map[string]any{
		"worker":    map[string]any{"id": "worker_one", "role": "read-only", "run_label": "run-a", "repository": t.TempDir()},
		"request":   map[string]any{"worker_id": "worker_one", "request_id": "request_one", "sequence": 1, "sender": "coordinating agent", "status": "completed", "reply": "Done.", "task": "Inspect"},
		"delivered": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "request_one.json"), record, 0600); err != nil {
		t.Fatal(err)
	}
	service, err := core.NewService(t.Context(), dir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	server, err := newServer(InProcess{Service: service, SessionID: "session-one"}, nil, nil).Connect(t.Context(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "run-fixture", Version: "1"}, nil).Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	wait := func(arguments map[string]any) core.RunBundle {
		t.Helper()
		result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "wait_for_run", Arguments: arguments})
		if err != nil || result.IsError {
			t.Fatalf("wait_for_run %v = %+v, %v", arguments, result, err)
		}
		data, _ := json.Marshal(result.StructuredContent)
		var bundle core.RunBundle
		if err := json.Unmarshal(data, &bundle); err != nil {
			t.Fatal(err)
		}
		return bundle
	}

	first := wait(map[string]any{"run_label": "run-a", "until_quiescent": true})
	if first.BundleID == "" || !first.Quiescent || len(first.Entries) != 1 || first.Entries[0].RequestID != "request_one" {
		t.Fatalf("first wait = %+v, want the finished request", first)
	}
	if again := wait(map[string]any{"until_quiescent": true}); again.BundleID != first.BundleID || !again.Repeat {
		t.Fatalf("wait without the ack = %+v, want the bundle again", again)
	}
	if empty := wait(map[string]any{"run_label": "run-a", "until_quiescent": true, "ack": first.BundleID}); empty.BundleID != "" ||
		!empty.Quiescent || len(empty.Entries) != 0 {
		t.Fatalf("wait after the ack = %+v, want an empty quiescent return", empty)
	}
}

func TestWaitForRunSendsTheDefaultsOfThisBuild(t *testing.T) {
	zero, ten := 0, 10
	for _, test := range []struct {
		name  string
		input runWaitInput
		want  core.RunWaitInput
	}{
		{"defaults", runWaitInput{}, core.RunWaitInput{DebounceSeconds: 20}},
		{"until quiescent", runWaitInput{UntilQuiescent: true}, core.RunWaitInput{UntilQuiescent: true, DebounceSeconds: 20, TimeoutSeconds: 1800}},
		{"explicit zeros", runWaitInput{UntilQuiescent: true, DebounceSeconds: &zero, TimeoutSeconds: &zero}, core.RunWaitInput{UntilQuiescent: true}},
		{"explicit timeout", runWaitInput{TimeoutSeconds: &ten}, core.RunWaitInput{DebounceSeconds: 20, TimeoutSeconds: 10}},
	} {
		if got := test.input.input(); got != test.want {
			t.Errorf("%s: %+v, want %+v", test.name, got, test.want)
		}
	}
}
