package integration

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestCodexQuestionContinuesTheWaitingRequest(t *testing.T) {
	const task = "Ask the user how to publish."
	const prompt = "Which output should I prepare?"
	const answer = "Markdown"
	const reply = "Continuing this request in Markdown."
	var received atomic.Int32
	model := func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Tools []modelTool
			Input []struct {
				Type   string
				CallID string `json:"call_id"`
				Output string
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		for _, item := range payload.Input {
			if item.Type != "function_call_output" || item.CallID != "publish-question" {
				continue
			}
			if !strings.Contains(item.Output, `"Markdown"`) {
				conversationReply(w, "incorrect-answer", "Unexpected answer: "+item.Output)
				return
			}

			received.Add(1)
			conversationReply(w, "question-answered", reply)
			return
		}

		if namespace, found := findModelTool(payload.Tools, "request_user_input"); found {
			call := map[string]any{
				"type": "function_call", "id": "item-question", "call_id": "publish-question", "name": "request_user_input",
				"arguments": `{"questions":[{"id":"format","header":"Output","question":"Which output should I prepare?","options":[{"label":"Plain text","description":"Use plain text."},{"label":"Markdown","description":"Include formatting."}]}]}`,
			}
			if namespace != "" {
				call["namespace"] = namespace
			}
			writeResponse(w, "ask-question", call)
			return
		}

		conversationReply(w, "missing-tool", "The normal worker turn did not expose request_user_input.")
	}

	h := newHarness(t, http.HandlerFunc(model))
	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", task)
	terminal := openTerminal(h)
	terminal.expect(h.context, t, "awaiting answer")
	terminal.typeKeys(t, "\x1bOR") // F3
	terminal.expect(h.context, t, prompt)
	terminal.expect(h.context, t, answer)
	status := cliJSON[core.RequestStatus](h, "status", receipt.RequestID)
	if status.Status != "working" || len(status.Questions) != 1 || status.Questions[0].State != "pending" {
		t.Fatalf("opening the worker question should leave it pending: %+v", status)
	}

	terminal.typeKeys(t, "\x1b[B\r\r")
	terminal.expect(h.context, t, "answered by the user in the TUI")
	result := cliJSON[testRequest](h, "wait", receipt.RequestID)
	if result.testReceipt != receipt || result.Status != "completed" || result.Reply != reply || received.Load() != 1 {
		t.Fatalf("waiting request result = %+v, answer deliveries = %d", result, received.Load())
	}
}

func TestPendingCodexQuestionExpires(t *testing.T) {
	for _, stop := range []struct {
		name string
		task string
		end  func(*harness, testReceipt)
		want string
	}{
		{name: "canceled", task: pendingQuestionTask, want: "canceled", end: func(h *harness, receipt testReceipt) {
			cliJSON[cancelReceipt](h, "cancel", receipt.WorkerID)
		}},
		{name: "disconnected", task: disconnectedQuestionTask, want: "failed", end: func(h *harness, _ testReceipt) {
			if err := os.WriteFile(filepath.Join(h.repo, "disconnect-question"), nil, 0600); err != nil {
				h.t.Fatal(err)
			}
		}},
	} {
		t.Run(stop.name, func(t *testing.T) {
			h := newSessionFixture(t)
			receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", stop.task)
			question := cliJSON[core.CoordinatorRequest](h, "wait", receipt.RequestID)
			if !question.AwaitingAnswer || len(question.Questions) != 1 || question.Questions[0].State != "pending" {
				t.Fatalf("first wait did not return the pending question: %+v", question)
			}

			// The second wait confirms the question with the first wait's ack,
			// as a coordinating agent does: a wait without it gets the still
			// unconfirmed question back until the worker's end expires it.
			stop.end(h, receipt)
			result := cliJSON[core.CoordinatorRequest](h, "wait", receipt.RequestID, "--ack", question.AckID)
			if result.AwaitingAnswer || result.Status != stop.want || len(result.Questions) != 1 ||
				result.Questions[0].State != "expired" || result.Questions[0].ID != question.Questions[0].ID {
				t.Fatalf("request after worker stops = %+v", result)
			}
		})
	}
}

// modelTool is a tool Codex offers the model: a function, or a namespace that
// groups functions.
type modelTool struct {
	Name  string
	Tools []modelTool
}

// findModelTool finds a function the model may call and the namespace it lies
// in. Codex 0.176 offers request_user_input as a top-level function; 0.177
// puts it into the namespace message_user, and the model's call then names
// that namespace.
func findModelTool(tools []modelTool, name string) (namespace string, found bool) {
	for _, tool := range tools {
		if tool.Name == name && len(tool.Tools) == 0 {
			return "", true
		}
		for _, inner := range tool.Tools {
			if inner.Name == name {
				return tool.Name, true
			}
		}
	}
	return "", false
}
