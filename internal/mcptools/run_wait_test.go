package mcptools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func privateRunToolFixture(t *testing.T) func(string, map[string]any) []byte {
	t.Helper()
	dir := t.TempDir()
	record, err := json.Marshal(map[string]any{
		"worker": map[string]any{"id": "worker_one", "name": "First worker", "role": "read-only", "run_label": "run-a", "repository": t.TempDir()},
		"request": map[string]any{
			"worker_id": "worker_one", "request_id": "request_one", "sequence": 1, "sender": "coordinating agent",
			"status": "completed", "reply": "Done.\r\nMore detail.", "task": "Inspect",
			"tool_groups": []map[string]any{
				{"kind": "exec", "status": "completed", "exit_code": 1},
				{"kind": "exec", "status": "declined"},
			},
		},
		"delivered": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "request_one.json"), record, 0600); err != nil {
		t.Fatal(err)
	}
	other := `{"worker":{"id":"worker_other","role":"read-only","run_label":"run-b"},"request":{"worker_id":"worker_other","request_id":"request_other","sequence":1,"sender":"coordinating agent","status":"completed"},"delivered":true}`
	if err := os.WriteFile(filepath.Join(dir, "request_other.json"), []byte(other), 0600); err != nil {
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
	t.Cleanup(func() { _ = server.Close() })
	client, err := mcp.NewClient(&mcp.Implementation{Name: "run-fixture", Version: "1"}, nil).Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return func(tool string, arguments map[string]any) []byte {
		t.Helper()
		result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: arguments})
		if err != nil || result.IsError {
			t.Fatalf("%s %v = %+v, %v", tool, arguments, result, err)
		}
		data, err := json.Marshal(result.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
}

func TestWaitForRunWorksInAPrivateSessionUnderItsSessionID(t *testing.T) {
	call := privateRunToolFixture(t)
	callWait := func(arguments map[string]any) []byte {
		t.Helper()
		return call("wait_for_run", arguments)
	}
	wait := func(arguments map[string]any) core.RunBundle {
		t.Helper()
		var bundle core.RunBundle
		if err := json.Unmarshal(callWait(arguments), &bundle); err != nil {
			t.Fatal(err)
		}
		return bundle
	}

	first := wait(map[string]any{"run_label": "run-a", "until_quiescent": true})
	if first.BundleID == "" || !first.Quiescent || len(first.Entries) != 1 || first.Entries[0].RequestID != "request_one" ||
		first.Entries[0].Reply != "Done.\r\nMore detail." {
		t.Fatalf("first wait = %+v, want the finished request", first)
	}
	var brief struct {
		BundleID string   `json:"bundle_id"`
		Repeat   bool     `json:"repeat"`
		WokeFor  string   `json:"woke_for"`
		Entries  []string `json:"entries"`
	}
	if err := json.Unmarshal(callWait(map[string]any{"until_quiescent": true, "brief": true}), &brief); err != nil {
		t.Fatal(err)
	}
	want := "First worker request_one completed | steps: 2 (1 failed, 1 denied) | cost: not reported | Done."
	if brief.BundleID != first.BundleID || !brief.Repeat || brief.WokeFor != core.WokeForRepeat ||
		len(brief.Entries) != 1 || brief.Entries[0] != want {
		t.Fatalf("brief wait without the ack = %+v, want the same bundle with %q", brief, want)
	}
	if empty := wait(map[string]any{"run_label": "run-a", "until_quiescent": true, "ack": brief.BundleID}); empty.BundleID != "" ||
		!empty.Quiescent || len(empty.Entries) != 0 {
		t.Fatalf("wait after the ack = %+v, want an empty quiescent return", empty)
	}
}

func TestPrivateTargetedReadsLeaveFinishedRequestsForRunWaitUntilAck(t *testing.T) {
	for _, read := range []struct {
		name string
		tool string
		args map[string]any
	}{
		{"status", "request_status", map[string]any{"request_id": "request_one"}},
		{"wait_one", "wait_for_reply", map[string]any{"request_id": "request_one"}},
		{"wait_several", "wait_for_reply", map[string]any{"request_ids": []string{"request_one", "request_other"}}},
	} {
		for _, order := range []string{"read_first", "run_first"} {
			t.Run(read.name+"/"+order, func(t *testing.T) {
				call := privateRunToolFixture(t)
				wait := func(ack string) core.RunBundle {
					t.Helper()
					var bundle core.RunBundle
					if err := json.Unmarshal(call("wait_for_run", map[string]any{"run_label": "run-a", "until_quiescent": true,
						"debounce_seconds": 0, "ack": ack}), &bundle); err != nil {
						t.Fatal(err)
					}
					return bundle
				}
				var oldID string
				if order == "run_first" {
					first := wait("")
					if first.BundleID == "" || len(first.Entries) != 1 || first.Entries[0].RequestID != "request_one" {
						t.Fatalf("first run wait = %+v, want request_one in a bundle", first)
					}
					oldID = first.BundleID
				}
				readReply := func(tool string, args map[string]any) string {
					t.Helper()
					var reply core.CoordinatorRequest
					if err := json.Unmarshal(call(tool, args), &reply); err != nil {
						t.Fatal(err)
					}
					if reply.RequestID != "request_one" || reply.Status != "completed" || reply.Reply != "Done.\r\nMore detail." {
						t.Fatalf("%s = %+v, want the finished reply", tool, reply)
					}
					return reply.AckID
				}
				id := readReply(read.tool, read.args)
				if (id != "") != (read.tool == "wait_for_reply") {
					t.Fatalf("%s ack %q", read.tool, id)
				}
				again := wait("")
				if again.BundleID == "" || len(again.Entries) != 1 || again.Entries[0].RequestID != "request_one" || again.Repeat != (oldID != "") || oldID != "" && again.BundleID != oldID {
					t.Fatalf("after %s: %+v", read.tool, again)
				}
				args := map[string]any{"request_id": "request_one"}
				ack := readReply("wait_for_reply", args)
				if ack == "" || id != "" && ack != id {
					t.Fatalf("targeted ack %q after %q", ack, id)
				}
				for range 2 {
					call("ack_delivery", map[string]any{"ack_id": ack})
				}
				if readReply("request_status", args) != "" || readReply("wait_for_reply", args) != "" {
					t.Fatal("confirmed request got a new ack")
				}
				if replay := wait(""); replay.BundleID != again.BundleID || !replay.Repeat || len(replay.Entries) != 1 {
					t.Fatalf("ack changed existing bundle: %+v", replay)
				}
				if empty := wait(again.BundleID); len(empty.Entries) != 0 {
					t.Fatalf("new bundle after ack: %+v", empty)
				}
			})
		}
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

func TestRunWaitAndRestartToolDescriptionsExplainTheirOptions(t *testing.T) {
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	server, err := newServer(&runSubmitCoordinator{}, nil, nil).Connect(t.Context(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "description-fixture", Version: "1"}, nil).Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	result, err := client.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, tool := range result.Tools {
		switch tool.Name {
		case "wait_for_run":
			checked++
			data, err := json.Marshal(tool.InputSchema)
			if err != nil {
				t.Fatal(err)
			}
			var schema struct {
				Properties map[string]struct{ Description string }
			}
			if err := json.Unmarshal(data, &schema); err != nil {
				t.Fatal(err)
			}
			desc := schema.Properties["until_quiescent"].Description
			for _, term := range []string{"running request", "review", "verifier", "correction round", "correction hold", "queued follow-up"} {
				if !strings.Contains(desc, term) {
					t.Errorf("until_quiescent description lacks %q: %s", term, desc)
				}
			}
		case "restart_request":
			checked++
			if !strings.HasPrefix(tool.Description, "Restart a working or stalled request") || !strings.Contains(tool.Description, "Prefer a Codex family") {
				t.Errorf("restart_request description should start with the action and explain families: %s", tool.Description)
			}
		}
	}
	if checked != 2 {
		t.Fatalf("found %d of the wait_for_run and restart_request tools", checked)
	}
}
