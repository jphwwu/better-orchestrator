package integration

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// wipRecordStagingFile is where the Git broker stages its record of a WIP
// commit after the branch has moved.
const wipRecordStagingFile = "better-orchestrator-wip-commit.tmp"

type wipCrash struct {
	receipt testReceipt
	tree    workerCheckout
	base    string
	wip     string
}

// crashBeforeTheWIPIsRecorded cancels a writer with partial work and ends the
// service after the Git broker moved the branch to the WIP commit, and before
// it recorded that commit. A pipe in the place of the record's staging file
// holds the service at that point. The cancel's answer is lost.
func crashBeforeTheWIPIsRecorded(t *testing.T, h *harness) wipCrash {
	t.Helper()
	base := commitInitialFile(h)
	gitInCheckout(h, h.repo, "config", "user.name", "Fixture")
	gitInCheckout(h, h.repo, "config", "user.email", "fixture@example.invalid")

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", missingAckTask)
	tree := waitForWritingCheckout(h, receipt.WorkerID)
	pollUntil(t, func() bool {
		return cliJSON[testRequest](h, "status", receipt.RequestID).Reply == partialReply
	})
	writeTestFile(t, filepath.Join(tree.Path, "wip.txt"), "partial")

	gate := filepath.Join(tree.GitDir, wipRecordStagingFile)
	if err := syscall.Mkfifo(gate, 0600); err != nil {
		t.Fatal(err)
	}
	cancel := h.command("cancel", receipt.WorkerID)
	if err := cancel.Start(); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, func() bool { return gitInCheckout(h, tree.Path, "rev-parse", "HEAD") != base })
	h.crash()
	_ = cancel.Wait()
	if err := os.Remove(gate); err != nil {
		t.Fatal(err)
	}

	return wipCrash{receipt: receipt, tree: tree, base: base, wip: gitInCheckout(h, tree.Path, "rev-parse", "HEAD")}
}

// assertWorkSavedOnce checks that the one WIP commit on the base holds the
// partial work and nothing is left beside it.
func (c wipCrash) assertWorkSavedOnce(t *testing.T, h *harness) {
	t.Helper()
	if count := gitInCheckout(h, c.tree.Path, "rev-list", "--count", c.base+"..HEAD"); count != "1" {
		t.Fatalf("commits since the base = %s, want the WIP commit alone", count)
	}
	if head := gitInCheckout(h, c.tree.Path, "rev-parse", "HEAD"); head != c.wip {
		t.Fatalf("HEAD = %s, want the WIP commit %s", head, c.wip)
	}
	if files := gitInCheckout(h, c.tree.Path, "diff", "--name-only", c.base, "HEAD"); files != "wip.txt" {
		t.Fatalf("files of the WIP commit = %q", files)
	}
	if contents := gitInCheckout(h, c.tree.Path, "show", "HEAD:wip.txt"); contents != "partial" {
		t.Fatalf("the WIP commit holds %q", contents)
	}
}

func (c wipCrash) assertClean(t *testing.T, h *harness) {
	t.Helper()
	if status := gitInCheckout(h, c.tree.Path, "status", "--porcelain"); status != "" {
		t.Fatalf("the work is in the checkout a second time: %q", status)
	}
}

func (c wipCrash) recovery(h *harness) *core.WorktreeRecovery {
	h.t.Helper()
	status := cliJSON[core.CoordinatorRequest](h, "status", c.receipt.RequestID)
	if status.WorktreeRecovery == nil {
		h.t.Fatalf("no recovery evidence: %+v", status)
	}
	return status.WorktreeRecovery
}

func TestCrashAfterTheWIPBranchUpdateAssignsTheCommitToItsRequest(t *testing.T) {
	// Only an identified conversation can confirm a delivery.
	h := inCodexThread(newSessionFixture(t), deliveryOwnerSession)
	crash := crashBeforeTheWIPIsRecorded(t, h)
	h.startService()
	crash.assertWorkSavedOnce(t, h)

	// Readers that arrive while the new service settles the interrupted step
	// see the same commit, before and after.
	mcpSession := connectMCP(h)
	args := map[string]any{"request_id": crash.receipt.RequestID}
	var readers sync.WaitGroup
	answers := make(chan *core.WorktreeRecovery, 4)
	readers.Go(func() { answers <- crash.recovery(h) })
	readers.Go(func() {
		answers <- cliJSON[core.RequestChanges](h, "changes", crash.receipt.RequestID).Worktree.Recovery
	})
	readers.Go(func() {
		answers <- mcpJSON[core.CoordinatorRequest](h, mcpSession, "request_status", args).WorktreeRecovery
	})
	readers.Go(func() {
		answers <- mcpJSON[core.RequestChanges](h, mcpSession, "request_changes", args).Worktree.Recovery
	})
	readers.Wait()
	close(answers)
	for r := range answers {
		if r == nil || r.WIPCommit != crash.wip || r.WIPState != "at_head" || r.WIPEvidence != "pending" && r.WIPEvidence != "verified" ||
			r.Head != crash.wip || r.Branch != crash.tree.Branch {
			t.Fatalf("evidence while the step was settled: %+v", r)
		}
	}
	pollUntil(t, func() bool { return crash.recovery(h).WIPEvidence == "verified" })
	crash.assertWorkSavedOnce(t, h)
	crash.assertClean(t, h)

	// Nothing was confirmed, and no restart or follow-up replays the save or
	// the continuation.
	// The result reaches no receiver for now: it is read and not confirmed.
	unconfirmed := cliJSON[core.CoordinatorRequest](h, "wait", crash.receipt.RequestID)
	if unconfirmed.Status != "interrupted" || unconfirmed.AckID == "" {
		t.Fatalf("interrupted request: %+v", unconfirmed)
	}
	next := cliJSON[testReceipt](h, "submit", crash.receipt.WorkerID, "--task", independent)
	if result := cliJSON[testRequest](h, "wait", next.RequestID); result.Status != "completed" {
		t.Fatalf("follow-up = %+v", result)
	}
	crash.assertWorkSavedOnce(t, h)
	followUp := cliJSON[core.CoordinatorRequest](h, "status", next.RequestID).WorktreeRecovery
	if followUp == nil || followUp.WIPCommit != "" || followUp.WIPEvidence != "" || strings.Contains(followUp.NextAction, "git reset") {
		t.Fatalf("the follow-up claims the interrupted request's commit: %+v", followUp)
	}

	reset := "git reset --soft " + crash.wip + "~1"
	assertContinuable := func() {
		t.Helper()
		r := crash.recovery(h)
		if r.WIPCommit != crash.wip || r.WIPState != "at_head" || r.WIPEvidence != "verified" ||
			!strings.Contains(r.WIPMessage, "before the service recorded this WIP commit") || !strings.Contains(r.NextAction, reset) {
			t.Fatalf("recovered evidence: %+v", r)
		}
		crash.assertWorkSavedOnce(t, h)
	}
	assertContinuable()

	// The evidence outlives another restart: reading consumes nothing.
	shutDown(h)
	h.startService()
	assertContinuable()

	// Work that arrived meanwhile stays beside the saved work.
	writeTestFile(t, filepath.Join(crash.tree.Path, "later.txt"), "written after the crash")
	metadata, err := sandbox.WorktreeMetadata(crash.tree.Path, crash.tree.CommonDir, crash.tree.GitDir, crash.tree.Branch)
	if err != nil {
		t.Fatal(err)
	}
	pollUntil(t, func() bool {
		_, err := os.Lstat(filepath.Join(crash.tree.GitDir, "index.lock"))
		return os.IsNotExist(err)
	})
	result, err := sandbox.RunGit(h.context, reset, crash.tree.Path, metadata)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("explicit continuation = %+v, %v", result, err)
	}

	// Its answer may be lost. Repeating it, also after a restart, changes
	// nothing, and no restart replays it.
	assertContinued := func() {
		t.Helper()
		if head := gitInCheckout(h, crash.tree.Path, "rev-parse", "HEAD"); head != crash.base {
			t.Fatalf("HEAD = %s, want the base %s", head, crash.base)
		}
		if status := gitInCheckout(h, crash.tree.Path, "status", "--porcelain"); status != "A  wip.txt\n?? later.txt" {
			t.Fatalf("the saved work after the reset = %q", status)
		}
		r := crash.recovery(h)
		if r.WIPCommit != crash.wip || r.WIPState != "not_at_head" || r.WIPEvidence != "consumed" || strings.Contains(r.NextAction, "git reset") {
			t.Fatalf("evidence after the continuation: %+v", r)
		}
	}
	assertContinued()
	shutDown(h)
	h.startService()
	assertContinued()

	// The result still waits, and confirming it late changes nothing.
	late := cliJSON[core.CoordinatorRequest](h, "wait", crash.receipt.RequestID)
	if late.AckID != unconfirmed.AckID {
		t.Fatalf("delivery after the restarts = %q, want the unconfirmed %q", late.AckID, unconfirmed.AckID)
	}
	cliJSON[core.DeliveryAck](h, "ack", late.AckID)
	assertContinued()

	if again, err := sandbox.RunGit(h.context, reset, crash.tree.Path, metadata); err != nil || again.ExitCode == 0 {
		t.Fatalf("repeated continuation = %+v, %v", again, err)
	}
	assertContinued()
}

// preWIPOwnerCommit is a build whose Git broker does not record which request
// a WIP commit belongs to.
const preWIPOwnerCommit = "dcca87533c3dd920432d29f47207d869c68e38e3"

func TestCrashOfAnOlderBuildLeavesTheWIPUnassigned(t *testing.T) {
	old, err := buildDeliveryRevision("pre-wip-owner", preWIPOwnerCommit)
	if err != nil {
		if strings.Contains(err.Error(), "git archive") {
			t.Skipf("the checkout lacks the older build: %v", err)
		}
		t.Fatal(err)
	}
	h := newSessionFixture(t)
	older := withBinary(h, old)
	shutDown(h)
	older.startService()
	crash := crashBeforeTheWIPIsRecorded(t, older)
	h.startService()
	crash.assertWorkSavedOnce(t, h)

	next := cliJSON[testReceipt](h, "submit", crash.receipt.WorkerID, "--task", independent)
	if result := cliJSON[testRequest](h, "wait", next.RequestID); result.Status != "completed" {
		t.Fatalf("follow-up = %+v", result)
	}

	r := crash.recovery(h)
	if r.WIPEvidence != "unproven" || r.Head != crash.wip || r.Branch != crash.tree.Branch ||
		strings.Contains(r.NextAction, "git reset") || strings.Contains(r.WIPMessage, "before the service recorded this WIP commit") {
		t.Fatalf("evidence of an older build's WIP commit: %+v", r)
	}
	crash.assertWorkSavedOnce(t, h)
	crash.assertClean(t, h)
}
