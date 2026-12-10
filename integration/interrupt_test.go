package integration

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

const (
	interruptWriteTask  = "Write a partial change and then keep working until interrupted."
	interruptQueuedTask = "Queued message that must wait for the interrupting one."
	interruptNowTask    = "Urgent message that interrupts the running request."
	interruptNowReply   = "Continued the conversation after the interrupt."
)

// interruptModel scripts the model: the write task runs a long command, the
// urgent task answers only when the conversation still holds the write task
// (the runtime session survived the stop), and every urgent or queued message
// is logged in the order the model saw it.
type interruptModel struct {
	mu   sync.Mutex
	seen []string
}

func (m *interruptModel) order() []string {
	m.mu.Lock()
	defer m.mu.Unlock()

	return slices.Clone(m.seen)
}

func (m *interruptModel) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		messages, err := modelUserMessages(r)
		if err != nil || len(messages) == 0 {
			http.Error(w, "expected an active request", http.StatusBadRequest)
			return
		}

		task := messages[len(messages)-1]
		switch task {
		case interruptWriteTask:
			cancelCommand(w, "write-until-interrupt", `{"cmd":"printf partial > shared.txt; sleep 25; printf finished > shared.txt","login":false,"yield_time_ms":10000}`)
		case interruptNowTask:
			m.record(task)
			if slices.Contains(messages, interruptWriteTask) {
				conversationReply(w, "urgent", interruptNowReply)
			} else {
				conversationReply(w, "urgent-lost", "The interrupted request is missing from my conversation.")
			}
		case interruptQueuedTask:
			m.record(task)
			conversationReply(w, "queued", "Answered the queued message.")
		default:
			conversationReply(w, "unexpected", "Unexpected task: "+task)
		}
	}
}

func (m *interruptModel) record(task string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seen = append(m.seen, task)
}

type interruptReceipt struct {
	testReceipt
	InterruptedRequestID string `json:"interrupted_request_id"`
}

type interruptedRequest struct {
	testRequest
	CanceledBy *struct {
		Source string `json:"source"`
		Action string `json:"action"`
	} `json:"canceled_by"`
	InterruptedBy string `json:"interrupted_by"`
	WIPCommit     string `json:"wip_commit"`
}

// An interrupting message stops the running writer without a WIP commit, keeps
// its partial changes and its runtime session, and starts at once, ahead of a
// message that was queued before it.
func TestInterruptAndSendStopsTheRunningRequestAndKeepsTheSession(t *testing.T) {
	for _, via := range []string{"CLI", "MCP"} {
		t.Run(via, func(t *testing.T) {
			model := &interruptModel{}
			h := newHarness(t, model.handler())
			base := commitInitialFile(h)
			gitInCheckout(h, h.repo, "config", "user.name", "Fixture")
			gitInCheckout(h, h.repo, "config", "user.email", "fixture@example.invalid")

			first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", interruptWriteTask)
			tree := waitForWritingCheckout(h, first.WorkerID)
			partialFile := filepath.Join(tree.Path, "shared.txt")
			pollUntil(t, func() bool {
				partial, _ := os.ReadFile(partialFile)
				return string(partial) == "partial"
			})

			queued := cliJSON[testReceipt](h, "submit", "--worker", first.WorkerID, "--task", interruptQueuedTask)
			var interrupting interruptReceipt
			if via == "CLI" {
				interrupting = cliJSON[interruptReceipt](h, "submit", "--worker", first.WorkerID, "--task", interruptNowTask, "--interrupt")
			} else {
				interrupting = mcpJSON[interruptReceipt](h, connectMCP(h), "submit_request", map[string]any{
					"worker_id": first.WorkerID, "task": interruptNowTask, "delivery": "interrupt",
				})
			}
			if interrupting.WorkerID != first.WorkerID || interrupting.InterruptedRequestID != first.RequestID {
				t.Fatalf("interrupting receipt = %+v, want worker %s interrupting %s", interrupting, first.WorkerID, first.RequestID)
			}

			stopped := cliJSON[interruptedRequest](h, "wait", first.RequestID)
			if stopped.Status != "canceled" || stopped.CanceledBy == nil || stopped.CanceledBy.Action != "interrupt" ||
				stopped.InterruptedBy != interrupting.RequestID || stopped.WIPCommit != "" {
				t.Fatalf("interrupted request = %+v, canceled by %+v", stopped, stopped.CanceledBy)
			}

			result := cliJSON[testRequest](h, "wait", interrupting.RequestID)
			if result.Status != "completed" || result.Reply != interruptNowReply {
				t.Fatalf("interrupting request = %+v, want a reply from the same session", result)
			}
			if later := cliJSON[testRequest](h, "wait", queued.RequestID); later.Status != "completed" {
				t.Fatalf("queued request = %+v", later)
			}
			if order := model.order(); !slices.Equal(order, []string{interruptNowTask, interruptQueuedTask}) {
				t.Fatalf("the model saw %q, want the interrupting message first", order)
			}

			if head := gitInCheckout(h, tree.Path, "rev-parse", "HEAD"); head != base {
				t.Fatalf("interrupt committed: HEAD = %s, base %s", head, base)
			}
			if partial := readFile(t, partialFile); partial != "partial" {
				t.Fatalf("partial change = %q, want it kept as it was", partial)
			}
			if status := gitInCheckout(h, tree.Path, "status", "--porcelain"); !strings.Contains(status, "shared.txt") {
				t.Fatalf("git status = %q, want the partial change uncommitted", status)
			}
		})
	}
}

// A coordinating agent cannot interrupt the worker of another conversation or
// of one it cannot name; nothing is recorded or stopped.
func TestInterruptRefusesWorkersOfAnotherConversation(t *testing.T) {
	h := newSessionFixture(t)
	caller := inCodexThread(h, deliveryOwnerSession)
	session := connectSession(caller, "Caller", "--shared")
	foreign := inClaudeConversation(h, deliveryOtherSession)

	for _, tc := range []struct {
		name    string
		caller  *harness
		refusal string
	}{
		{"worker of another conversation", caller, "worker belongs to another conversation"},
		{"caller without conversation", h, "worker belongs to a conversation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			receipt := cliJSON[testReceipt](foreign, "start", "--repo", h.repo, "--task", missingAckTask)
			pollUntil(t, func() bool {
				return cliJSON[testRequest](foreign, "status", receipt.RequestID).Reply == partialReply
			})

			output, err := tc.caller.command("submit", "--worker", receipt.WorkerID, "--task", "Stop that.", "--interrupt").CombinedOutput()
			if err == nil || !strings.Contains(string(output), tc.refusal) {
				t.Fatalf("CLI interrupt = %q, %v, want a refusal %q", output, err, tc.refusal)
			}
			if tc.caller == caller {
				expectMCPRequestError(h, session, "submit_request", map[string]string{
					"worker_id": receipt.WorkerID, "task": "Stop that.", "delivery": "interrupt",
				}, tc.refusal)
			}
			if status := cliJSON[testRequest](foreign, "status", receipt.RequestID); status.Status != "working" {
				t.Fatalf("a refused interrupt changed the request: %+v", status)
			}
		})
	}
}
