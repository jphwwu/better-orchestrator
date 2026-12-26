package integration

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// A provider that rejects the login with API status 401 until Claude Code ran
// once outside the worker sandbox stands for an expired login that Claude
// Code cannot save renewed inside the sandbox (ticket 17 of the OpenCode
// integration). The worker renews it once and runs the request again. The
// provider asks Claude Code not to retry a rejection itself, which it would
// otherwise do ten times with a growing delay.
func TestClaudeCodeRenewsARejectedLoginOutsideTheSandboxAndRetries(t *testing.T) {
	const renewalPrompt = "Reply with OK."
	for _, role := range []string{"read-only", "writing"} {
		t.Run(role, func(t *testing.T) {
			var renewed atomic.Bool
			var rejected, renewals, replies atomic.Int32
			h := newClaudeCodeHarness(t, func(w http.ResponseWriter, _ *http.Request, request claudeModelRequest) {
				if claudeRequestMentions(request, renewalPrompt) {
					renewals.Add(1)
					if len(request.Tools) != 0 {
						t.Errorf("the renewal offered tools: %+v", request.Tools)
					}
					renewed.Store(true)
					claudeSSE(w, request.Model, 1, "end_turn", claudePacket{"type": "text", "text": "OK"})
					return
				}
				if !renewed.Load() {
					rejected.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("X-Should-Retry", "false")
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"OAuth token has expired."}}`)
					return
				}
				claudeSSE(w, request.Model, replies.Add(1), "end_turn", claudePacket{"type": "text", "text": "Reviewed after the renewal."})
			})
			if role == "writing" {
				commitInitialFile(h)
			}

			receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--role", role, "--repo", h.repo, "--task", "Review.")
			result := cliJSON[core.Request](h, "wait", receipt.RequestID)
			if result.Status != "completed" || result.Reply != "Reviewed after the renewal." {
				t.Fatalf("request after the renewal = %+v", result)
			}
			if rejected.Load() == 0 || renewals.Load() != 1 || replies.Load() != 1 {
				t.Errorf("provider saw %d rejected requests, %d renewals and %d replies; want some, 1 and 1",
					rejected.Load(), renewals.Load(), replies.Load())
			}

			follow := cliJSON[testReceipt](h, "submit", "--worker", receipt.WorkerID, "--task", "Review again.")
			if result := cliJSON[core.Request](h, "wait", follow.RequestID); result.Status != "completed" {
				t.Fatalf("follow-up after the renewal = %+v", result)
			}
		})
	}
}

// A login the renewal cannot fix fails the request once, without a second
// renewal or a retry loop.
func TestClaudeCodeReportsALoginTheRenewalCannotFix(t *testing.T) {
	var requests atomic.Int32
	h := newClaudeCodeHarness(t, func(w http.ResponseWriter, _ *http.Request, _ claudeModelRequest) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Should-Retry", "false")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`)
	})

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--repo", h.repo, "--task", "Review.")
	result := cliJSON[core.Request](h, "wait", receipt.RequestID)
	if result.Status != "failed" || !strings.Contains(result.Error, "renewing the login outside the worker sandbox did not help") {
		t.Fatalf("request with an unfixable login = %+v", result)
	}
	if strings.Contains(result.Error, "invalid x-api-key") {
		t.Errorf("the error passes on the provider's text: %s", result.Error)
	}
	if count := requests.Load(); count > 12 {
		t.Errorf("provider saw %d requests; the worker retried in a loop", count)
	}
}

// Two workers started together on an expired login both name it, in the CLI,
// over MCP and in the terminal UI, and reading the status delivers nothing.
func TestClaudeCodeNamesAnExpiredLoginForParallelStarts(t *testing.T) {
	var requests atomic.Int32
	tasks := []string{"Review parallel fixture A.", "Review parallel fixture B."}
	arrived := []chan struct{}{make(chan struct{}), make(chan struct{})}
	var first [2]sync.Once
	h := newClaudeCodeHarness(t, func(w http.ResponseWriter, r *http.Request, request claudeModelRequest) {
		requests.Add(1)
		for i, task := range tasks {
			if claudeRequestMentions(request, task) {
				first[i].Do(func() { close(arrived[i]) })
				select {
				case <-arrived[1-i]:
				case <-r.Context().Done():
					t.Errorf("provider request for %q ended before the other start reached the provider", task)
					return
				case <-time.After(eventDeadline):
					t.Errorf("provider request for %q did not overlap the other start", task)
					return
				}
				break
			}
		}
		rejectExpiredClaudeLogin(w)
	})
	session := connectMCP(h)

	var receipts []testReceipt
	for _, task := range tasks {
		receipts = append(receipts, mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
			"runtime": "claude-code", "repository": h.repo, "task": task,
		}))
	}

	var causes []string
	for _, receipt := range receipts {
		pollUntil(t, func() bool {
			return cliJSON[core.RequestStatus](h, "status", receipt.RequestID).Status == "failed"
		})
		status := cliJSON[core.RequestStatus](h, "status", receipt.RequestID)
		inspected := mcpJSON[core.RequestStatus](h, session, "request_status", map[string]any{"request_id": receipt.RequestID})
		if status.ResultRead || inspected.ResultRead {
			t.Errorf("reading the status marked request %s as delivered", receipt.RequestID)
		}
		result := cliJSON[core.Request](h, "wait", receipt.RequestID)
		if status.Error != result.Error || inspected.Error != result.Error {
			t.Errorf("errors differ: CLI status %q, MCP %q, CLI wait %q", status.Error, inspected.Error, result.Error)
		}
		causes = append(causes, result.Error)
	}
	for i, reached := range arrived {
		select {
		case <-reached:
		default:
			t.Errorf("provider did not receive %q", tasks[i])
		}
	}

	for _, cause := range causes {
		if !strings.Contains(cause, "authentication failed (API status 401, login expired)") ||
			!strings.Contains(cause, "claude auth login") || strings.Contains(cause, "OAuth token") {
			t.Errorf("error = %q", cause)
		}
	}
	openTerminalAt(h, 40, 250).expect(h.context, t, "login expired")
	if count := requests.Load(); count > 24 {
		t.Errorf("provider saw %d requests; the workers retried in a loop", count)
	}
}

// A login that expires after a tool ran is renewed, and the tool does not run
// again.
func TestClaudeCodeDoesNotRepeatAToolAfterTheLoginExpired(t *testing.T) {
	const renewalPrompt = "Reply with OK."
	var renewed atomic.Bool
	var calls, replayed atomic.Int32
	h := newClaudeCodeHarness(t, func(w http.ResponseWriter, _ *http.Request, request claudeModelRequest) {
		switch {
		case claudeRequestMentions(request, renewalPrompt):
			renewed.Store(true)
			claudeSSE(w, request.Model, 1, "end_turn", claudePacket{"type": "text", "text": "OK"})
		case renewed.Load():
			replayed.Add(1)
			claudeSSE(w, request.Model, 3, "end_turn", claudePacket{"type": "text", "text": "Unexpected replay."})
		case calls.Load() != 0:
			rejectExpiredClaudeLogin(w)
		default:
			calls.Add(1)
			claudeSSE(w, request.Model, 2, "tool_use", claudePacket{
				"type": "tool_use", "id": "toolu_fixture_read", "name": "Read",
				"input": claudePacket{"file_path": "shared.txt"},
			})
		}
	})
	commitInitialFile(h)

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--repo", h.repo, "--task", "Review.")
	result := cliJSON[core.Request](h, "wait", receipt.RequestID)
	if result.Status != "failed" || !strings.Contains(result.Error, "login expired") ||
		!strings.Contains(result.Error, "send the request again") {
		t.Fatalf("request whose login expired after a tool = %+v", result)
	}
	if count := calls.Load(); count != 1 {
		t.Errorf("the model was asked for the tool %d times, want 1", count)
	}
	if count := replayed.Load(); count != 0 {
		t.Errorf("the model received %d requests after renewal, want none", count)
	}
}

func rejectExpiredClaudeLogin(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Should-Retry", "false")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"OAuth token has expired."}}`)
}

func claudeRequestMentions(request claudeModelRequest, text string) bool {
	for _, message := range request.Messages {
		for _, block := range message.Content {
			if strings.Contains(block.Text, text) {
				return true
			}
		}
	}
	return false
}
