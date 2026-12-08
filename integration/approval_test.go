package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"

	"path/filepath"
	"strings"
	"testing"
	"time"
)

type observedApproval struct {
	ID       string
	State    string
	Command  string
	Cwd      string
	Purpose  string
	Result   string
	ExitCode *int `json:"exit_code"`
}

func TestUserAllowsOnceAndDeniesIdenticalCommand(t *testing.T) {
	const command = "printf x >> attempts.txt"
	const purpose = "Record one test attempt"
	observed := make(chan string, 2)

	model := func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Input []struct {
				CallID string `json:"call_id"`
				Type   string
				Output string
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		next := 1
		for _, item := range payload.Input {
			if item.Type != "function_call_output" {
				continue
			}
			switch item.CallID {
			case "attempt-1":
				next = 2
			case "attempt-2":
				observed <- item.Output
				scriptedReply(w, r)
				return
			}
		}
		args, _ := json.Marshal(map[string]any{"cmd": command, "justification": purpose, "sandbox_permissions": "require_escalated", "login": false})
		id := fmt.Sprintf("attempt-%d", next)
		writeResponse(w, id, map[string]any{"type": "function_call", "id": id, "call_id": id, "name": "exec_command", "arguments": string(args)})
	}

	h := newHarness(t, http.HandlerFunc(model))
	commitInitialFile(h)
	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--ask-approvals", "--task", "Request the same operation twice.")
	terminal := openTerminal(h)

	var previousID string
	for _, keys := range []string{"a", "d"} {
		// Wait for a distinct pending callback in request status before opening it.
		var pending observedApproval
		for pending.ID == "" {
			status := cliJSON[struct {
				Approvals     []observedApproval
				Status, Error string
			}](h, "status", receipt.RequestID)
			for _, entry := range status.Approvals {
				if entry.State == "pending" && entry.ID != previousID {
					pending = entry
					break
				}
			}
			if status.Status == "completed" || status.Status == "failed" {
				t.Fatalf("turn ended before approval: %+v", status)
			}
			if pending.ID == "" {
				select {
				case <-h.context.Done():
					t.Fatal("missing approval")
				case <-time.After(40 * time.Millisecond):
				}
			}
		}
		previousID = pending.ID
		terminal.expect(h.context, t, "F4 review "+pending.ID)
		terminal.typeKeys(t, "\x1bOS")
		terminal.expect(h.context, t, "Approval "+pending.ID)
		terminal.expect(h.context, t, receipt.WorkerID)
		terminal.expect(h.context, t, pending.Cwd)
		terminal.expect(h.context, t, "elevated permissions")
		terminal.expect(h.context, t, purpose)
		terminal.expect(h.context, t, command)
		terminal.expect(h.context, t, "Allow once")
		terminal.typeKeys(t, keys)
	}

	result := mcpJSON[struct {
		Status, Reply string
		Approvals     []observedApproval
	}](h, connectMCP(h), "wait_for_reply", map[string]any{"request_id": receipt.RequestID})
	if result.Reply != reply || len(result.Approvals) != 2 {
		t.Fatalf("turn did not continue: %+v", result)
	}
	allowed, denied := result.Approvals[0], result.Approvals[1]
	if allowed.State != "allowed" || allowed.Result != "completed" || allowed.ExitCode == nil || *allowed.ExitCode != 0 || denied.State != "denied" || denied.Result != "declined" {
		t.Fatalf("wrong decision or execution result: %+v", result)
	}
	if contents, err := os.ReadFile(filepath.Join(allowed.Cwd, "attempts.txt")); err != nil || string(contents) != "x" {
		t.Fatalf("want one execution: %q, %v", contents, err)
	}
	if output := <-observed; !strings.Contains(strings.ToLower(output), "reject") && !strings.Contains(strings.ToLower(output), "deni") {
		t.Fatalf("model did not receive denial: %s", output)
	}
}
