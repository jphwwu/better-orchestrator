package integration

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// claudeRequestHas reports whether any text block the provider got contains
// text.
func claudeRequestHas(request claudeModelRequest, text string) bool {
	for _, message := range request.Messages {
		for _, block := range message.Content {
			if strings.Contains(block.Text, text) || strings.Contains(string(block.Content), text) {
				return true
			}
		}
	}
	return false
}

// A message sent now reaches the running turn of a writing Claude Code
// worker: Claude Code reads it once the running command finishes, and the
// same turn answers it.
func TestSendNowReachesTheRunningClaudeCodeTurn(t *testing.T) {
	const bashID = "toolu_send_now_sleep"
	var calls atomic.Int32
	h := newClaudeCodeHarness(t, func(w http.ResponseWriter, _ *http.Request, request claudeModelRequest) {
		call := calls.Add(1)
		switch {
		case call == 1:
			claudeSSE(w, request.Model, call, "tool_use", claudePacket{"type": "tool_use", "id": bashID, "name": "Bash",
				"input": claudePacket{"command": "sleep 6", "description": "Run the long check"}})
		case claudeRequestHas(request, sendNowMessage):
			claudeSSE(w, request.Model, call, "end_turn", claudePacket{"type": "text", "text": sendNowReply})
		default:
			claudeSSE(w, request.Model, call, "end_turn", claudePacket{"type": "text", "text": "The message sent now did not reach this turn."})
		}
	})

	commitInitialFile(h)
	first := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--role", "writing", "--repo", h.repo, "--task", sendNowTask)
	// A writing worker prepares its sandbox before the first model call.
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	pollUntilContext(t, ctx, func() bool {
		if calls.Load() >= 1 {
			return true
		}
		if status := cliJSON[testRequest](h, "status", first.RequestID); status.Status != "working" && status.Status != "queued" {
			t.Fatalf("request = %+v before the model was called", status)
		}
		return false
	})

	receipt := cliJSON[sendNowReceipt](h, "submit", "--worker", first.WorkerID, "--task", sendNowMessage, "--now")
	if receipt.RequestID != first.RequestID || !receipt.SentIntoRunningRequest {
		t.Fatalf("receipt = %+v, want the running request %s", receipt, first.RequestID)
	}

	result := cliJSON[sentNowRequest](h, "wait", first.RequestID)
	if result.Status != "completed" || result.Reply != sendNowReply {
		t.Fatalf("request = %+v after %d model calls, want the turn to go on with the message", result.testRequest, calls.Load())
	}
	if len(result.SentNow) != 1 || result.SentNow[0].Text != sendNowMessage {
		t.Fatalf("sent_now = %+v", result.SentNow)
	}
}

func TestClaudeCodeLateSendNowReturnsTheReceiptOnRetry(t *testing.T) {
	const submissionID = "claude-send-now-late"
	var calls atomic.Int32
	var messagesSeen atomic.Int32
	h := newClaudeCodeHarness(t, func(w http.ResponseWriter, _ *http.Request, request claudeModelRequest) {
		call := calls.Add(1)
		if call == 1 {
			claudeSSE(w, request.Model, call, "tool_use", claudePacket{"type": "tool_use", "id": "toolu_late_send_now", "name": "Bash",
				"input": claudePacket{"command": "sleep 16", "description": "Run a check past the Send now deadline"}})
			return
		}
		for _, message := range request.Messages {
			if message.Role != "user" {
				continue
			}
			for _, block := range message.Content {
				// Claude Code puts the message into the tool result it follows.
				messagesSeen.Add(int32(strings.Count(block.Text, sendNowMessage) + strings.Count(string(block.Content), sendNowMessage)))
			}
		}
		claudeSSE(w, request.Model, call, "end_turn", claudePacket{"type": "text", "text": sendNowReply})
	})
	commitInitialFile(h)
	first := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--role", "writing", "--repo", h.repo, "--task", sendNowTask)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	pollUntilContext(t, ctx, func() bool {
		if calls.Load() >= 1 {
			return true
		}
		if status := cliJSON[testRequest](h, "status", first.RequestID); status.Status != "working" && status.Status != "queued" {
			t.Fatalf("request = %+v before the model was called", status)
		}
		return false
	})

	args := []string{"submit", "--worker", first.WorkerID, "--task", sendNowMessage, "--now", "--submission-id", submissionID}
	out, err := h.command(args...).CombinedOutput()
	if err == nil || !strings.Contains(string(out), core.ErrSendNowUnknown.Error()) {
		t.Fatalf("send now = %q, %v, want unknown outcome", out, err)
	}
	result := cliJSON[core.Request](h, "wait", first.RequestID, "--tool-groups")
	if result.Status != "completed" || result.Reply != sendNowReply || messagesSeen.Load() != 1 {
		t.Fatalf("result = %s, reply %q, model saw the message %d times", result.Status, result.Reply, messagesSeen.Load())
	}
	if len(result.SentNow) != 1 || !result.SentNow[0].ConfirmedLate || result.SentNow[0].Text != sendNowMessage ||
		result.SentNow[0].SubmissionID != submissionID {
		t.Fatalf("sent_now = %+v, want the message once, confirmed late", result.SentNow)
	}
	if receipt := cliJSON[sendNowReceipt](h, args...); receipt.RequestID != first.RequestID || !receipt.SentIntoRunningRequest {
		t.Fatalf("retry = %+v, want the receipt of %s", receipt, first.RequestID)
	}
	if workers := cliJSON[core.WorkerList](h, "list"); len(workers.Workers) != 1 || len(workers.Workers[0].RequestIDs) != 1 {
		t.Fatalf("the retry created a request: %+v", workers.Workers)
	}
}

// An OpenCode whose ACP handshake does not offer steering (the fixture
// answers like OpenCode 2.4) cannot take a message mid-turn: send now is
// refused over MCP, and nothing changes. OpenCode takes an interrupt, so
// the refusal names interrupt & send next to the queue.
func TestSendNowIsRefusedForAnOpenCodeWithoutSteering(t *testing.T) {
	h := newOpenCodeFixture(t)
	session := connectSession(h, "OpenCode send now")
	active := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{"repository": h.repo, "runtime": "opencode", "task": "Wait for cancel."})
	pollUntil(t, func() bool {
		return mcpJSON[core.RequestStatus](h, session, "request_status", map[string]any{"request_id": active.RequestID}).Reply != ""
	})

	expectMCPRequestError(h, session, "submit_request", map[string]any{
		"worker_id": active.WorkerID, "task": sendNowMessage, "delivery": "now",
	}, "OpenCode 2.5 does); use interrupt & send or queue it")
	if status := mcpJSON[core.RequestStatus](h, session, "request_status", map[string]any{"request_id": active.RequestID}); status.Status != "working" || len(status.SentNow) != 0 {
		t.Fatalf("a refused message changed the request: %+v", status)
	}
	mcpJSON[core.CancelResult](h, session, "cancel_worker", map[string]any{"worker_id": active.WorkerID})
}

// A read-only Claude Code worker without dependency caches reads its task as
// plain text, so nothing reaches its running turn: send now is refused, and
// the worker says so for the TUI.
func TestSendNowIsRefusedForAClaudeCodeWorkerThatCannotTakeIt(t *testing.T) {
	var calls atomic.Int32
	h := newClaudeCodeHarness(t, func(w http.ResponseWriter, r *http.Request, request claudeModelRequest) {
		call := calls.Add(1)
		serveClaudeSSE(w, request.Model, call, "end_turn", func() { <-r.Context().Done() }, claudePacket{"type": "text", "text": "Still reading."})
	})

	first := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--repo", h.repo, "--task", sendNowTask)
	pollUntil(t, func() bool { return calls.Load() >= 1 })

	output, err := h.command("submit", "--worker", first.WorkerID, "--task", sendNowMessage, "--now").CombinedOutput()
	if err == nil || !strings.Contains(string(output), "nothing can reach its running turn); use interrupt & send or queue it") {
		t.Fatalf("send now = %q, %v; want the refusal", output, err)
	}
	workers := cliJSON[core.WorkerList](h, "list")
	if len(workers.Workers) != 1 || !strings.Contains(workers.Workers[0].SendNowUnavailable, "plain text") {
		t.Fatalf("workers = %+v, want send now unavailable", workers.Workers)
	}
	if status := cliJSON[sentNowRequest](h, "status", first.RequestID); status.Status != "working" || len(status.SentNow) != 0 {
		t.Fatalf("a refused message changed the request: %+v", status)
	}
	cliJSON[testReceipt](h, "cancel", first.WorkerID)
}
