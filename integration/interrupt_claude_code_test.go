package integration

import (
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// A read-only Claude Code worker keeps its session when an interrupting
// message stops its turn: the message continues the same conversation, which
// the provider sees as the earlier messages in the new request.
func TestInstalledClaudeCodeReadOnlyWorkerKeepsItsSessionAfterAnInterrupt(t *testing.T) {
	const firstTask = "Read example.txt and keep going."
	const urgentTask = "Stop and tell me what you read."
	const urgentReply = "I read example.txt."
	var requests atomic.Int32
	var mu sync.Mutex
	var urgent claudeModelRequest
	h := newClaudeCodeHarness(t, func(w http.ResponseWriter, r *http.Request, request claudeModelRequest) {
		number := requests.Add(1)
		switch number {
		case 1:
			// A complete assistant message, so that a session exists.
			claudeSSE(w, request.Model, number, "tool_use",
				claudePacket{"type": "tool_use", "id": "toolu_interrupt_read", "name": "Read", "input": claudePacket{"file_path": "example.txt"}})
		case 2:
			serveClaudeSSE(w, request.Model, number, "end_turn", func() { <-r.Context().Done() },
				claudePacket{"type": "text", "text": "Still reading."})
		default:
			mu.Lock()
			urgent = request
			mu.Unlock()
			claudeSSE(w, request.Model, number, "end_turn", claudePacket{"type": "text", "text": urgentReply})
		}
	})
	writeClaudeTestFile(t, filepath.Join(h.repo, "example.txt"), "old\n")

	first := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--repo", h.repo, "--task", firstTask)
	pollUntil(t, func() bool { return requests.Load() >= 2 })
	// Claude Code saves its session a moment after the model's first message;
	// an interrupt before that opens a new session (see the coordinating guide).
	time.Sleep(3 * time.Second)

	interrupting := cliJSON[interruptReceipt](h, "submit", "--worker", first.WorkerID, "--task", urgentTask, "--interrupt")
	if interrupting.InterruptedRequestID != first.RequestID {
		t.Fatalf("receipt = %+v, want the first request interrupted", interrupting)
	}
	if stopped := cliJSON[core.Request](h, "wait", first.RequestID); stopped.Status != "canceled" {
		t.Fatalf("interrupted request = %+v", stopped)
	}
	result := cliJSON[testRequest](h, "wait", interrupting.RequestID)
	if result.Status != "completed" || result.Reply != urgentReply {
		t.Fatalf("interrupting request = %+v", result)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(urgent.Messages) < 3 {
		t.Fatalf("the provider got %d messages after the interrupt, want the resumed session's earlier turns too", len(urgent.Messages))
	}
	var text strings.Builder
	for _, block := range urgent.Messages[0].Content {
		text.WriteString(block.Text)
	}
	if !strings.Contains(text.String(), firstTask) {
		t.Fatalf("the session did not resume: its first message is %q", text.String())
	}
}
