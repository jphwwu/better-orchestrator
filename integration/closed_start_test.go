package integration

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Only the TUI can close an active worker. Hold the fake runtime at
// initialization until the checkout exists and the TUI closes the writer.
func closeStartingWriter(h *harness, session *mcp.ClientSession, stateDir string) testReceipt {
	h.t.Helper()
	gitInCheckout(h, h.repo, "config", "user.name", "Fixture")
	gitInCheckout(h, h.repo, "config", "user.email", "fixture@example.invalid")
	repoGate(h)(true)
	start := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
		"repository": h.repo, "role": "writing", "runtime": "opencode", "model": conformanceWriterModel, "task": "Write.",
	})
	var tree *core.Worktree
	pollUntil(h.t, func() bool {
		workers := mcpJSON[core.WorkerList](h, session, "list_workers", struct{}{}).Workers
		if len(workers) != 1 || workers[0].ID != start.WorkerID || !workers[0].StartupPending {
			h.t.Fatalf("expected a starting writer: %+v", workers)
		}
		tree = workers[0].Worktree
		return tree != nil
	})
	if err := local.UserClientFor(local.SessionInfo{StateDir: stateDir}).CloseWorker(h.context, start.WorkerID); err != nil {
		h.t.Fatal(err)
	}
	if _, err := os.Stat(tree.Path); !os.IsNotExist(err) || gitInCheckout(h, h.repo, "branch", "--list", tree.Branch) != "" {
		h.t.Fatalf("checkout was not rolled back: %+v, stat: %v", tree, err)
	}
	return start
}

func TestPrivateMCPSubmitExplainsOnlyItsOwnClosedStart(t *testing.T) {
	h := newOpenCodeFixture(t)
	session := connectSession(h, "Writer", "--session", "writer")
	info := mcpJSON[sessionInfo](h, session, "session_info", struct{}{})
	start := closeStartingWriter(h, session, info.StateDir)
	input := map[string]any{"worker_id": start.WorkerID, "task": "Continue."}
	other := connectSession(h, "Other", "--session", "other")
	expectMCPRequestError(h, other, "submit_request", input, "worker not found")
	expectMCPRequestError(h, session, "submit_request", input, "closed during startup")
	result := mcpJSON[core.CoordinatorRequest](h, session, "wait_for_reply", map[string]any{"request_id": start.RequestID})
	if result.Status != "canceled" || result.AckID == "" {
		t.Fatalf("private session lost the cancellation: %+v", result)
	}
}

func TestCLIAndMCPSubmitToAClosedStartPreserveTheOnlyResult(t *testing.T) {
	h := newOpenCodeFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	session := connectMCP(owner)
	start := closeStartingWriter(owner, session, h.stateDir)
	input := map[string]any{"worker_id": start.WorkerID, "task": "Continue.", "submission_id": "retry"}
	submit := func(caller *harness, id, want string) {
		t.Helper()
		out, diagnostic, err := cliOutput(caller, "submit", "--worker", id, "--task", "Continue.", "--submission-id", "retry")
		if err == nil || out != "" || !strings.Contains(diagnostic, want) {
			t.Fatalf("submit: %q, %q, %v, want refusal %q", out, diagnostic, err, want)
		}
	}
	other := inClaudeConversation(h, deliveryOtherSession)
	submit(other, start.WorkerID, "worker not found")
	submit(owner, "worker_unknown", "worker not found")
	expectMCPRequestError(other, connectMCP(other), "submit_request", input, "worker not found")

	// Lose a targeted wait and leave an MCP submission unread while the
	// same conversation retries over the CLI.
	loseTargetedDelivery(t, owner, "wait", start.RequestID)
	disconnect := sendUnobservedMCPCall(owner, "submit_request", input)
	submit(owner, start.WorkerID, "closed during startup")
	disconnect()
	expectMCPRequestError(owner, session, "submit_request", input, start.RequestID)

	// The CLI has exited, but its coordinator reads the output only
	// after MCP has received the same result.
	var unread bytes.Buffer
	cmd := owner.command("wait", start.RequestID)
	cmd.Stdout = &unread
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	first := mcpJSON[core.CoordinatorRequest](owner, session, "wait_for_reply", map[string]any{"request_id": start.RequestID})
	var late core.CoordinatorRequest
	if err := json.Unmarshal(unread.Bytes(), &late); err != nil {
		t.Fatal(err)
	}
	if first.RequestID != start.RequestID || first.Status != "canceled" || first.AckID == "" ||
		late.RequestID != start.RequestID || late.Status != "canceled" || late.AckID != first.AckID {
		t.Fatalf("MCP and CLI lost the original cancellation: %+v, %+v", first, late)
	}
	bundle := waitAny(owner)
	requireDelivery(t, bundle.requests(t), start, "canceled")
	mcpJSON[core.DeliveryAck](owner, session, "ack_delivery", map[string]any{"ack_id": bundle.bundle(t)})
	requireNoOwnedWorkers(t, waitAny(owner))
}

func TestOlderCLIAndMCPSubmitToAClosedStartCannotConfirmIt(t *testing.T) {
	binary := olderBinary(t)
	h := newOpenCodeFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	start := closeStartingWriter(owner, connectMCP(owner), h.stateDir)
	older := withBinary(owner, binary)
	session := connectMCP(older)
	out, diagnostic, err := cliOutput(older, "submit", "--worker", start.WorkerID, "--task", "Continue.")
	if err == nil || out != "" || !strings.Contains(diagnostic, "closed during startup") {
		t.Fatalf("old CLI submit: %q, %q, %v", out, diagnostic, err)
	}
	expectMCPRequestError(older, session, "submit_request", map[string]any{
		"worker_id": start.WorkerID, "task": "Continue.",
	}, "closed during startup")
	refused := olderWaitForReply(older, session, start.RequestID)
	requireOlderClientRefused(t, refused.IsError, toolText(refused))
	requireDelivery(t, waitAny(owner).requests(t), start, "canceled")
}
