package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecoveryKeepsBranchBeforeFinalWorktreeCheck(t *testing.T) {
	t.Parallel()
	repo, state := initMergedRepository(t), t.TempDir()
	service, worker, shutdown := startFinishedWriterIn(t, state, repo, twoCommits)
	publish(t, repo, worker.Worktree.Branch)
	review, err := service.cleanupCandidate(worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	review.authority, review.deleteBranch, review.allowMerged = removalByClose, true, true
	preview, err := service.inspectReview(t.Context(), review)
	if err != nil || preview.Token == "" {
		t.Fatalf("preview = %+v, %v", preview, err)
	}

	// Capture the actual on-disk acceptance inside the last merged-work
	// inspection. Another actor removes the checkout before the final check.
	var pending *worktreeRemoval
	inspections := 0
	review.beforeRemove = func(CleanupPreview) string {
		inspections++
		if inspections == 2 {
			pending = loadRemoval(t, service, worker)
			closeGit(t, repo, "worktree", "remove", "--", worker.Worktree.Path)
		}
		return ""
	}
	if _, err := service.removeInspectedWorktree(t.Context(), review, preview.Token); err == nil || pending == nil {
		t.Fatalf("expected a refusal during the final inspection: %v", err)
	}
	shutdown()
	// Crash before the service could record the failed check.
	before := writeRemovalRecord(t, state, worker, *pending)
	if pending.Accepted.DeleteBranch {
		t.Error("the preliminary record authorizes branch deletion by an older service")
	}
	assertUnverifiedRemovalHeld(t, &crashedClose{stateDir: state, worker: worker, before: before})
}

func TestRecoveryKeepsBranchOfOlderAcceptanceWithoutFinalCheck(t *testing.T) {
	t.Parallel()
	c := newCrashedClose(t, func(t *testing.T, c *crashedClose) {
		tree := c.worker.Worktree
		evidence, err := branchEvidence(tree.CommonDir, tree.Branch, tree.BaseCommit)
		if err != nil {
			t.Fatal(err)
		}
		legacy := worktreeRemoval{Worktree: *tree, Accepted: &removalAcceptance{
			Operation: "legacy", Authority: removalByClose, Head: tree.BaseCommit, Token: "token",
			BranchTip: tree.BaseCommit, BranchEvidence: evidence, DeleteBranch: true,
		}}
		c.before = writeRemovalRecord(t, c.stateDir, c.worker, legacy)
		c.removeCheckout(t)
	})
	assertUnverifiedRemovalHeld(t, c)
}

func assertUnverifiedRemovalHeld(t *testing.T, c *crashedClose) {
	t.Helper()
	for range 2 {
		service := restartService(t, c.stateDir)
		if !branchExists(t, c.worker.Repository, c.branch()) {
			t.Fatal("restart deleted the branch without a final check")
		}
		if archivedWorker(t, service, c.worker.ID).WorktreeRemoved {
			t.Fatal("restart confirmed an unverified removal")
		}
		if note := service.removalNote(c.worker); !strings.Contains(note, "final check") || !strings.Contains(note, "Inspect") {
			t.Fatalf("missing explanation or next step: %q", note)
		}
		c.requireRecordUnchanged(t)
	}
}

func TestWorktreeCleanupExplainsMissingOwnership(t *testing.T) {
	t.Parallel()
	service, worker := startFinishedWriter(t, initStartupTestRepository(t), nil)
	if err := os.Remove(filepath.Join(worker.Worktree.GitDir, worktreeOwnerFile)); err != nil {
		t.Fatal(err)
	}
	preview, err := service.PreviewCleanup(worker.ID)
	if err != nil || preview.Token != "" || !strings.Contains(preview.Blocked, "ownership") || !strings.Contains(preview.Blocked, "Save local work") {
		t.Fatalf("preview = %+v, %v", preview, err)
	}
	requireUnconfirmedClose(t, service, worker, closeWriterFor(t, service, worker), "Save local work", true)
}

func TestWorktreeRemovalRechecksOwnershipAfterPreview(t *testing.T) {
	t.Parallel()
	service, worker := startFinishedWriter(t, initStartupTestRepository(t), nil)
	review, err := service.cleanupCandidate(worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := service.inspectReview(t.Context(), review)
	if err != nil || preview.Token == "" {
		t.Fatalf("preview = %+v, %v", preview, err)
	}
	review.beforeRemove = func(CleanupPreview) string {
		if err := os.Remove(filepath.Join(worker.Worktree.GitDir, worktreeOwnerFile)); err != nil {
			t.Fatal(err)
		}
		return ""
	}
	_, err = service.removeInspectedWorktree(t.Context(), review, preview.Token)
	if err == nil || !strings.Contains(err.Error(), "ownership") || !strings.Contains(err.Error(), "Save local work") {
		t.Fatalf("ownership failure = %v", err)
	}
	if _, err := os.Stat(worker.Worktree.Path); err != nil || !branchExists(t, worker.Repository, worker.Worktree.Branch) {
		t.Fatalf("lost worktree or branch: %v", err)
	}
}
