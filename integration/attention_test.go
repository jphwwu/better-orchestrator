package integration

import (
	"context"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestAttentionOpensResultsAcrossSessionsAndKeepsThemRead(t *testing.T) {
	h := newSessionFixture(t)
	private := connectSession(h, "review", "--session", "attention-review")
	reply := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", independent)
	cliJSON[testRequest](h, "wait", reply.RequestID)

	terminal := openTerminalAt(h, 22, 60)
	ctx, cancel := context.WithTimeout(h.context, 15*time.Second)
	defer cancel()
	terminal.expect(ctx, t, "•1")
	terminal.typeKeys(t, "\x1bOR") // F3
	terminal.expect(ctx, t, "Independent session ready.")
	pollUntil(t, func() bool {
		return cliJSON[core.RequestStatus](h, "status", reply.RequestID).ResultRead
	})

	terminal.typeKeys(t, "Draft for the shared worker")
	terminal.expect(ctx, t, "Draft for the shared worker")
	failure := mcpJSON[testReceipt](h, private, "start_worker", map[string]any{
		"repository": h.repo, "task": failedUsageTask,
	})
	request := map[string]any{"request_id": failure.RequestID}
	result := mcpJSON[core.RequestStatus](h, private, "wait_for_reply", request)
	if result.Status != "failed" || result.ResultRead {
		t.Fatalf("failure before opening = %+v", result)
	}

	terminal.expect(ctx, t, "review ✕1")
	terminal.expect(ctx, t, "F3 attention")
	terminal.typeKeys(t, "\x1b[<0;2;22M") // Click F3 in the footer, there while something needs the user.
	terminal.expect(ctx, t, "Intentional fixture failure.")
	pollUntil(t, func() bool {
		return mcpJSON[core.RequestStatus](h, private, "request_status", request).ResultRead
	})

	terminal.detach(ctx, t)
	reopened := openTerminalAt(h, 22, 60)
	// Nothing needs the user any more, so the footer has no F3 button; the key
	// still answers once the worker's conversation is open.
	reopened.expectConversation(ctx, t, h.repo)
	reopened.typeKeys(t, "\x1bOR")
	reopened.expect(ctx, t, "No items need attention")
}
