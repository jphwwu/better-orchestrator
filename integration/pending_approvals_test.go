package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"
)

func TestPendingApprovalsPreserveInputAndReturnInArrivalOrder(t *testing.T) {
	const initialTask = "Keep working while the terminal is open."
	const initialReply = "Work finished while the terminal was closed."
	const draftPrefix = "Keep the current"
	const draftSuffix = " conversation."
	const draftReply = "I received your full message in this conversation."
	const olderTask = "First approval."
	const newerTask = "Second approval."
	const oldestApprovalKey = "\x1b[15~"

	continueWork := make(chan struct{})
	requestOlder := make(chan struct{})
	requestNewer := make(chan struct{})
	model := func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Input []struct {
				Type    string
				Role    string
				Content []struct{ Text string }
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		var task string
		for _, item := range payload.Input {
			if item.Type == "function_call_output" {
				conversationReply(w, "approved-operation-result", "Approval decision received.")
				return
			}
			if item.Role == "user" && len(item.Content) != 0 {
				task = taskWithoutRevision(item.Content[0].Text)
			}
		}

		switch task {
		case initialTask:
			select {
			case <-continueWork:
				conversationReply(w, "continued", initialReply)
			case <-r.Context().Done():
			}
		case draftPrefix + draftSuffix:
			conversationReply(w, "draft", draftReply)
		case olderTask:
			requestTestApproval(w, r, requestOlder, "older", olderTask)
		case newerTask:
			requestTestApproval(w, r, requestNewer, "newer", newerTask)
		default:
			http.Error(w, "unexpected task: "+task, http.StatusBadRequest)
		}
	}

	h := newHarness(t, http.HandlerFunc(model))
	commitInitialFile(h)
	olderRepo := filepath.Join(filepath.Dir(h.repo), "older")
	newerRepo := filepath.Join(filepath.Dir(h.repo), "newer")
	gitInCheckout(h, h.repo, "clone", "--quiet", h.repo, olderRepo)
	gitInCheckout(h, h.repo, "clone", "--quiet", h.repo, newerRepo)

	current := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", initialTask)
	terminal := openTerminal(h)
	terminal.expect(h.context, t, initialTask)
	terminal.typeKeys(t, draftPrefix)
	terminal.expect(h.context, t, "› "+draftPrefix)

	// Start the workers in the reverse order of their approval requests.
	newer := cliJSON[testReceipt](h, "start", "--repo", newerRepo, "--role", "writing", "--ask-approvals", "--task", newerTask)
	older := cliJSON[testReceipt](h, "start", "--repo", olderRepo, "--role", "writing", "--ask-approvals", "--task", olderTask)
	close(requestOlder)
	terminal.expect(h.context, t, "older awaiting approval")
	olderID := requireApprovalState(h, older, "pending")
	close(requestNewer)
	terminal.expect(h.context, t, "newer awaiting approval")
	newerID := requireApprovalState(h, newer, "pending")

	terminal.typeKeys(t, draftSuffix)
	terminal.expect(h.context, t, "› "+draftPrefix+draftSuffix)
	terminal.typeKeys(t, "\r")
	terminal.expect(h.context, t, "User · queued")

	terminal.detach(h.context, t)
	close(continueWork)
	if result := cliJSON[testRequest](h, "wait", current.RequestID); result.Reply != initialReply {
		t.Fatalf("worker did not finish with the terminal detached: %+v", result)
	}

	terminal = openTerminal(h)
	terminal.expect(h.context, t, initialReply)
	terminal.expect(h.context, t, draftReply)
	terminal.expect(h.context, t, "older awaiting approval")
	terminal.expect(h.context, t, "newer awaiting approval")

	terminal.typeKeys(t, oldestApprovalKey)
	reviewContext, cancel := context.WithTimeout(h.context, 5*time.Second)
	defer cancel()
	terminal.expect(reviewContext, t, "Approval "+olderID)
	terminal.expect(reviewContext, t, "Worker "+older.WorkerID)
	terminal.typeKeys(t, "d")
	terminal.expect(h.context, t, "Approval denied")
	requireApprovalState(h, older, "denied")
	requireApprovalState(h, newer, "pending")
	if result := cliJSON[testRequest](h, "wait", older.RequestID); result.Status != "completed" {
		t.Fatalf("older worker did not continue after the denial: %+v", result)
	}

	terminal.typeKeys(t, oldestApprovalKey)
	terminal.expect(h.context, t, "Approval "+newerID)
	terminal.expect(h.context, t, "Worker "+newer.WorkerID)
	terminal.detach(h.context, t)

	terminal = openTerminal(h)
	// The denied step was the only one, so the writer ended without a commit.
	terminal.expect(h.context, t, "older no commit")
	terminal.expect(h.context, t, "newer awaiting approval")
	terminal.typeKeys(t, oldestApprovalKey)
	terminal.expect(h.context, t, "Approval "+newerID)
	terminal.expect(h.context, t, "Allow once")
	terminal.typeKeys(t, "a")
	terminal.expect(h.context, t, "Approval allowed")
	requireApprovalState(h, newer, "allowed")
}

func requestTestApproval(w http.ResponseWriter, r *http.Request, release <-chan struct{}, callID, purpose string) {
	select {
	case <-release:
	case <-r.Context().Done():
		return
	}

	arguments, err := json.Marshal(map[string]any{
		"cmd": "touch approval-check", "justification": purpose, "sandbox_permissions": "require_escalated", "login": false,
	})
	if err != nil {
		panic(err)
	}
	writeResponse(w, "response-"+callID, map[string]any{
		"type": "function_call", "id": callID, "call_id": callID, "name": "exec_command", "arguments": string(arguments),
	})
}

func requireApprovalState(h *harness, receipt testReceipt, state string) string {
	h.t.Helper()
	result := cliJSON[struct{ Approvals []observedApproval }](h, "status", receipt.RequestID)
	if len(result.Approvals) != 1 || result.Approvals[0].State != state {
		h.t.Fatalf("approval for %s should be %s: %+v", receipt.WorkerID, state, result)
	}

	return result.Approvals[0].ID
}
