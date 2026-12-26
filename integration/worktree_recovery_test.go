package integration

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/runtimeowner"
)

func TestWorktreeRecoveryAcrossCLISharedMCPAndF10(t *testing.T) {
	var calls atomic.Int32
	h := newHarness(t, checkProvider(t, []checkStep{{"Check the worktree", "", "Checked."}}, &calls))
	head := commitInitialFile(h)
	h = inCodexThread(h, deliveryOwnerSession)
	writer := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing",
		"--task", "Check the worktree", "--check", "true")
	result := cliJSON[core.CoordinatorRequest](h, "wait", writer.RequestID)
	if result.Status != "completed" || result.AckID == "" {
		t.Fatalf("finished check must have a pending delivery: %+v", result)
	}
	tree := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), writer.WorkerID)
	inspect := func() core.RequestChanges { return cliJSON[core.RequestChanges](h, "changes", writer.RequestID) }
	if got := inspect(); !got.Acceptance.Ready {
		t.Fatalf("unheld worktree: %+v", got.Acceptance)
	}
	before := gitInCheckout(h, tree.Path, "status", "--porcelain")
	h.crash()
	dir := runtimeowner.Directory(h.stateDir, writer.WorkerID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const ownership = "ownership record from a future build"
	record := filepath.Join(dir, "future-attempt.record")
	writeTestFile(t, record, ownership)
	h.startService()

	loseTargetedDelivery(t, h, "changes", writer.RequestID)
	status := cliJSON[core.CoordinatorRequest](h, "status", writer.RequestID)
	session := connectMCP(h)
	args := map[string]any{"request_id": writer.RequestID}
	mcpStatus := mcpJSON[core.CoordinatorRequest](h, session, "request_status", args)
	r := status.WorktreeRecovery
	if r == nil || r.Hold == "" || r.Path != tree.Path || r.Branch != tree.Branch || r.Head != head ||
		status.AckID != "" || mcpStatus.AckID != "" || !reflect.DeepEqual(r, mcpStatus.WorktreeRecovery) {
		t.Fatalf("CLI and MCP recovery state: %+v / %+v", r, mcpStatus.WorktreeRecovery)
	}
	blocked, mcp := inspect(), mcpJSON[core.RequestChanges](h, session, "request_changes", args)
	if blocked.Acceptance.Ready || blocked.Acceptance.CheckMatch != "unverified" ||
		blocked.Acceptance.NextAction != r.NextAction || !reflect.DeepEqual(blocked, mcp) {
		t.Fatalf("CLI and MCP held inspection: %+v / %+v", blocked, mcp)
	}

	terminal := openTerminalAt(h, 48, 210)
	ctx, cancel := context.WithTimeout(h.context, eventDeadline)
	defer cancel()
	terminal.expect(ctx, t, "F10 changes")
	terminal.typeKeys(t, "\x1b[21~")
	for _, line := range []string{"Acceptance · blocked", "Worktree held", r.Hold, r.Path, r.Branch, r.Head, r.NextAction} {
		terminal.expect(ctx, t, line)
	}
	if strings.Contains(terminal.contents(), "Acceptance · ready") {
		t.Fatal("F10 promoted a held worktree")
	}
	terminal.detach(ctx, t)
	replay := cliJSON[core.CoordinatorRequest](h, "wait", writer.RequestID)
	if replay.AckID != result.AckID || readFile(t, record) != ownership || calls.Load() != 1 ||
		gitInCheckout(h, tree.Path, "rev-parse", "HEAD") != head || gitInCheckout(h, tree.Path, "status", "--porcelain") != before {
		t.Fatalf("inspection changed the delivery, ownership record or worktree: %+v", replay)
	}
	loseTargetedDelivery(t, h, "ack", replay.AckID)
	if ack := cliJSON[core.DeliveryAck](h, "ack", replay.AckID); ack.AckID != replay.AckID {
		t.Fatalf("replayed acknowledgment: %+v", ack)
	}
	if got := inspect(); got.Acceptance.Ready || got.Worktree.Recovery == nil || got.Worktree.Recovery.Hold != r.Hold {
		t.Fatalf("acknowledgment released the hold: %+v", got)
	}

	// This fixture has no unmanaged process. Remove its synthetic ownership
	// record offline, then let startup check the remaining process records.
	h.crash()
	if err := os.Remove(record); err != nil {
		t.Fatal(err)
	}
	h.startService()
	pollUntil(t, func() bool {
		got := inspect()
		return got.Acceptance.Ready && got.Worktree.Revision.Head == head && got.Worktree.Recovery.Hold == ""
	})
}
