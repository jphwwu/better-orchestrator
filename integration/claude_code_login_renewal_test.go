package integration

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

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
