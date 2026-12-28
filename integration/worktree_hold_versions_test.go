package integration

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/runtimeowner"
)

// preHoldEvidenceCommit is the last build whose inspection says nothing about
// what holds a worktree, although it holds the worktree as later builds do.
const preHoldEvidenceCommit = "2c4d3d5c928a72a31a270a0dd304037c68e822bb"

func preHoldEvidenceBinary(t *testing.T) string {
	t.Helper()
	binary, err := buildDeliveryRevision("pre-hold-evidence", preHoldEvidenceCommit)
	if err != nil {
		if strings.Contains(err.Error(), "git archive") {
			t.Skipf("the checkout lacks the older build: %v", err)
		}
		t.Fatal(err)
	}
	return binary
}

// shutDown stops the harness's service as an update does, so that the next
// build finds no socket of the previous one.
func shutDown(h *harness) {
	h.t.Helper()
	if err := h.service.Process.Signal(os.Interrupt); err != nil {
		h.t.Fatal(err)
	}
	if err := h.service.Wait(); err != nil {
		h.t.Fatalf("service did not stop cleanly: %v", err)
	}
}

// The hold comes from a process record that neither build can read. The reads
// of both builds, on both sides of the socket, must not accept the worktree,
// release the hold or confirm the delivery.
func TestWorktreeHoldStaysAcrossOlderAndNewerCounterparts(t *testing.T) {
	old := preHoldEvidenceBinary(t)
	h := newSessionFixture(t)
	commitInitialFile(h)
	shutDown(h)
	older := inCodexThread(withBinary(h, old), deliveryOwnerSession)
	older.startService()

	writer := cliJSON[testReceipt](older, "start", "--repo", h.repo, "--role", "writing",
		"--task", independent, "--check", "true", "--commit", "never")
	result := cliJSON[core.CoordinatorRequest](older, "wait", writer.RequestID)
	if result.Status != "completed" || result.AckID == "" {
		t.Fatalf("finished writer must have a pending delivery: %+v", result)
	}
	tree := findWritingCheckout(t, cliJSON[listedWorktrees](older, "list"), writer.WorkerID)
	head := gitInCheckout(h, tree.Path, "rev-parse", "HEAD")
	current := inCodexThread(h, deliveryOwnerSession)
	if got := cliJSON[core.RequestChanges](older, "changes", writer.RequestID); !got.Acceptance.Ready {
		t.Fatalf("unheld worktree: %+v", got.Acceptance)
	}

	shutDown(older)
	records := runtimeowner.Directory(h.stateDir, writer.WorkerID)
	if err := os.MkdirAll(records, 0700); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(records, "future-attempt.record")
	const ownership = "ownership record from a future build"
	writeTestFile(t, record, ownership)

	args := map[string]any{"request_id": writer.RequestID}
	assertUntouched := func() {
		t.Helper()
		if readFile(t, record) != ownership || gitInCheckout(h, tree.Path, "rev-parse", "HEAD") != head ||
			gitInCheckout(h, tree.Path, "status", "--porcelain") != "" {
			t.Fatal("a reader changed the record or the checkout")
		}
	}
	// The newer readers ask an older service, which reports no evidence.
	assertNewerReadersRefuse := func() {
		t.Helper()
		mcpSession := connectMCP(current)
		// A legacy diff can modify the real index even if the answer
		// would be rejected. Refuse before any such inspection.
		const update = "better-orchestrator update"
		stdout, stderr, err := cliOutput(current, "changes", writer.RequestID)
		if err == nil || stdout != "" || !strings.Contains(stderr, update) {
			t.Fatalf("newer CLI did not refuse the older service: %q, %q, %v", stdout, stderr, err)
		}
		expectMCPRequestError(current, mcpSession, "request_changes", args, update)
		for _, status := range []core.CoordinatorRequest{
			cliJSON[core.CoordinatorRequest](current, "status", writer.RequestID),
			mcpJSON[core.CoordinatorRequest](current, mcpSession, "request_status", args),
		} {
			if status.WorktreeRecovery != nil || status.AckID != "" {
				t.Fatalf("older service status: %+v", status)
			}
		}
		terminal := openTerminalAt(current, 48, 210)
		ctx, cancel := context.WithTimeout(h.context, eventDeadline)
		defer cancel()
		terminal.expect(ctx, t, "F10 changes")
		terminal.typeKeys(t, "\x1b[21~")
		terminal.expect(ctx, t, update)
		if strings.Contains(terminal.contents(), "Acceptance · ready") {
			t.Fatal("newer F10 promoted a worktree the older service holds")
		}
		terminal.detach(ctx, t)
		assertUntouched()
	}

	older.startService()
	// The older build on its own accepts the held worktree. That is what the
	// newer client must not repeat.
	if got := cliJSON[core.RequestChanges](older, "changes", writer.RequestID); !got.Acceptance.Ready {
		t.Fatalf("older build refused the held worktree itself: %+v", got.Acceptance)
	}
	// Only the matching older client gets a body from this service.
	loseTargetedDelivery(t, older, "changes", writer.RequestID)
	assertNewerReadersRefuse()

	// Update the service. The same readers, and the older ones, now ask a
	// build that reports the hold.
	shutDown(older)
	current.startService()
	// A disconnected new reader must also leave the delivery unconfirmed.
	loseTargetedDelivery(t, current, "changes", writer.RequestID)
	mcpSession := connectMCP(current)
	status := cliJSON[core.CoordinatorRequest](current, "status", writer.RequestID)
	recovery := status.WorktreeRecovery
	if recovery == nil || recovery.Hold == "" || status.AckID != "" {
		t.Fatalf("hold lost by the update: %+v", status)
	}
	blocker := "worktree held: " + recovery.Hold
	olderMCP := connectMCP(older)
	reads := map[string]core.RequestChanges{
		"older CLI": cliJSON[core.RequestChanges](older, "changes", writer.RequestID),
		"older MCP": mcpJSON[core.RequestChanges](older, olderMCP, "request_changes", args),
		"newer CLI": cliJSON[core.RequestChanges](current, "changes", writer.RequestID),
		"newer MCP": mcpJSON[core.RequestChanges](current, mcpSession, "request_changes", args),
	}
	for name, got := range reads {
		if got.Acceptance.Ready || !slices.Contains(got.Acceptance.Blockers, blocker) {
			t.Fatalf("%s accepted the held worktree: %+v", name, got.Acceptance)
		}
	}
	terminal := openTerminalAt(older, 48, 210)
	ctx, cancel := context.WithTimeout(h.context, eventDeadline)
	defer cancel()
	terminal.expect(ctx, t, "F10 changes")
	terminal.typeKeys(t, "\x1b[21~")
	terminal.expect(ctx, t, "Acceptance · blocked")
	terminal.expect(ctx, t, recovery.Hold)
	if strings.Contains(terminal.contents(), "Acceptance · ready") {
		t.Fatal("older F10 promoted a held worktree")
	}
	terminal.detach(ctx, t)

	// Readers of both builds read at once, and see the same hold. An older
	// client's status drops the field it does not know, so it says nothing.
	var readers sync.WaitGroup
	for _, client := range []*harness{current, older, current, older} {
		commands := []string{"changes"}
		if client == current {
			commands = append(commands, "status")
		}
		readers.Go(func() {
			for _, command := range commands {
				output, err := client.command(command, writer.RequestID).CombinedOutput()
				if err != nil || !strings.Contains(string(output), recovery.Hold) {
					t.Errorf("%s of %s: %v\n%s", command, filepath.Base(client.binary), err, output)
				}
			}
		})
	}
	readers.Wait()
	assertUntouched()

	// Roll the service back. The hold stays, and no read has confirmed the
	// delivery: it still waits for the same confirmation.
	shutDown(current)
	older.startService()
	assertNewerReadersRefuse()
	shutDown(older)
	current.startService()
	again := cliJSON[core.CoordinatorRequest](current, "wait", writer.RequestID)
	if again.AckID != result.AckID {
		t.Fatalf("delivery after reads and updates = %q, want the pending %q", again.AckID, result.AckID)
	}
	if ack := cliJSON[core.DeliveryAck](current, "ack", again.AckID); ack.AckID != result.AckID {
		t.Fatalf("acknowledgment: %+v", ack)
	}
	held := cliJSON[core.RequestChanges](current, "changes", writer.RequestID)
	if held.Acceptance.Ready || !slices.Contains(held.Acceptance.Blockers, blocker) {
		t.Fatalf("confirming the delivery released the hold: %+v", held.Acceptance)
	}
	assertUntouched()
}
