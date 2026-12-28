package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readRemovalBytes(t *testing.T, stateDir string, worker Worker) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(stateDir, worktreeRemovalFilename(worker.ID)))
	if err != nil {
		t.Fatal(err)
	}

	return data
}

func writeRemovalRecord(t *testing.T, stateDir string, worker Worker, record worktreeRemoval) []byte {
	t.Helper()
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, worktreeRemovalFilename(worker.ID)), data, 0o600); err != nil {
		t.Fatal(err)
	}

	return data
}

// acceptedRecord is what the service saves for a close before Git runs.
func acceptedRecord(t *testing.T, worker Worker, authority string, deleteBranch bool) worktreeRemoval {
	t.Helper()
	tree := worker.Worktree
	evidence, err := branchEvidence(tree.CommonDir, tree.Branch, tree.BaseCommit)
	if err != nil {
		t.Fatal(err)
	}

	return worktreeRemoval{Worktree: *tree, Checked: true, Accepted: &removalAcceptance{
		Operation: "op-crashed", Authority: authority, Head: tree.BaseCommit, Token: "accepted-token",
		BranchTip: tree.BaseCommit, BranchEvidence: evidence, DeleteBranch: deleteBranch,
	}}
}

func loadRemoval(t *testing.T, service *Service, worker Worker) *worktreeRemoval {
	t.Helper()
	record, err := service.loadWorktreeRemoval(worker)
	if err != nil || record == nil {
		t.Fatalf("removal record = %+v, %v", record, err)
	}

	return record
}

func TestCloseSavesItsAcceptanceBeforeItDeletesTheBranchAtTheRecordedTip(t *testing.T) {
	t.Parallel()
	service, worker := startFinishedWriter(t, initStartupTestRepository(t), nil)

	result := closeWriterFor(t, service, worker)

	if !result.WorktreeRemoved || !result.BranchRemoved {
		t.Fatalf("result = %+v", result)
	}
	record := loadRemoval(t, service, worker)
	accepted := record.Accepted
	if accepted == nil || accepted.Authority != removalByClose || !accepted.DeleteBranch || accepted.Operation == "" ||
		accepted.BranchTip != worker.Worktree.BaseCommit || accepted.Token == "" || !record.Removed || !record.BranchRemoved {
		t.Fatalf("record = %+v, accepted = %+v", record, accepted)
	}
}

func TestReviewedCleanupKeepsTheBranchAndRecordsNoBranchAuthority(t *testing.T) {
	t.Parallel()
	service, worker := startFinishedWriter(t, initStartupTestRepository(t), func(t *testing.T, checkout string) {
		if err := os.WriteFile(filepath.Join(checkout, "scratch.txt"), []byte("x"), 0o600); err != nil {
			t.Error(err)
		}
	})
	if err := service.CloseWorker(t.Context(), worker.ID); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(worker.Worktree.Path, "scratch.txt")); err != nil {
		t.Fatal(err)
	}
	preview, err := service.PreviewCleanup(worker.ID)
	if err != nil || preview.Blocked != "" {
		t.Fatalf("preview = %+v, %v", preview, err)
	}
	if _, err := os.Stat(filepath.Join(service.stateDir, worktreeRemovalFilename(worker.ID))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a preview saved a removal record: %v", err)
	}

	if _, err := service.RemoveWorktree(worker.ID, preview.Token); err != nil {
		t.Fatal(err)
	}

	record := loadRemoval(t, service, worker)
	if record.Accepted == nil || record.Accepted.Authority != removalByCleanup || record.Accepted.DeleteBranch || !record.Removed {
		t.Fatalf("record = %+v, accepted = %+v", record, record.Accepted)
	}
	if !branchExists(t, worker.Repository, worker.Worktree.Branch) {
		t.Fatal("the reviewed cleanup deleted the branch")
	}
}

func TestStaleTokenAcceptsNothing(t *testing.T) {
	t.Parallel()
	service, worker := startFinishedWriter(t, initStartupTestRepository(t), func(t *testing.T, checkout string) {
		if err := os.WriteFile(filepath.Join(checkout, "scratch.txt"), []byte("x"), 0o600); err != nil {
			t.Error(err)
		}
	})
	if err := service.CloseWorker(t.Context(), worker.ID); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(worker.Worktree.Path, "scratch.txt")); err != nil {
		t.Fatal(err)
	}
	preview, err := service.PreviewCleanup(worker.ID)
	if err != nil || preview.Token == "" {
		t.Fatalf("preview = %+v, %v", preview, err)
	}
	if err := os.WriteFile(filepath.Join(worker.Worktree.Path, "new.txt"), []byte("work"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := service.RemoveWorktree(worker.ID, preview.Token); err == nil {
		t.Fatal("a stale token removed the worktree")
	}
	if _, err := service.RemoveWorktree(worker.ID, "expired"); err == nil {
		t.Fatal("an unknown token removed the worktree")
	}
	if _, err := os.Stat(filepath.Join(service.stateDir, worktreeRemovalFilename(worker.ID))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused removal saved an acceptance: %v", err)
	}
	if _, err := os.Stat(filepath.Join(worker.Worktree.Path, "new.txt")); err != nil {
		t.Fatalf("the new file is gone: %v", err)
	}
}

func TestACleanupThatCannotSaveItsAcceptanceRemovesNothing(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	service, worker, _ := startFinishedWriterIn(t, stateDir, initStartupTestRepository(t), func(t *testing.T, checkout string) {
		if err := os.WriteFile(filepath.Join(checkout, "scratch.txt"), []byte("x"), 0o600); err != nil {
			t.Error(err)
		}
	})
	if err := service.CloseWorker(t.Context(), worker.ID); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(worker.Worktree.Path, "scratch.txt")); err != nil {
		t.Fatal(err)
	}
	preview, err := service.PreviewCleanup(worker.ID)
	if err != nil || preview.Token == "" {
		t.Fatalf("preview = %+v, %v", preview, err)
	}
	// A directory where the record belongs makes the save fail.
	if err := os.Mkdir(filepath.Join(stateDir, worktreeRemovalFilename(worker.ID)), 0o700); err != nil {
		t.Fatal(err)
	}

	if _, err := service.RemoveWorktree(worker.ID, preview.Token); err == nil || !strings.Contains(err.Error(), "record worktree removal") {
		t.Fatalf("removal = %v, want the failed save", err)
	}
	if _, err := os.Stat(worker.Worktree.Path); err != nil {
		t.Fatalf("the worktree is gone: %v", err)
	}
	if listed := archivedWorker(t, service, worker.ID); listed.WorktreeRemoved {
		t.Fatal("the worker is marked removed")
	}
}

func TestAutoArchiveDoesNotAcceptARemoval(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	_, worker, shutdown := startFinishedWriterIn(t, stateDir, initStartupTestRepository(t), nil)
	shutdown()

	restarted := restartService(t, stateDir)

	if _, err := os.Stat(filepath.Join(stateDir, worktreeRemovalFilename(worker.ID))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a restart saved a removal record: %v", err)
	}
	if listed := archivedWorker(t, restarted, worker.ID); listed.WorktreeRemoved {
		t.Fatal("the worktree was removed without an acceptance")
	}
}

// crashedClose is a closed writer whose service stopped after it saved the
// acceptance of a close. step then leaves the checkout and repository as the
// crash at that point would have.
type crashedClose struct {
	stateDir string
	worker   Worker
	before   []byte
}

func newCrashedClose(t *testing.T, step func(t *testing.T, c *crashedClose)) *crashedClose {
	t.Helper()
	stateDir := t.TempDir()
	_, worker, shutdown := startFinishedWriterIn(t, stateDir, initStartupTestRepository(t), nil)
	shutdown()
	c := &crashedClose{stateDir: stateDir, worker: worker}
	c.before = writeRemovalRecord(t, stateDir, worker, acceptedRecord(t, worker, removalByClose, true))
	if step != nil {
		step(t, c)
	}

	return c
}

func (c *crashedClose) removeCheckout(t *testing.T) {
	t.Helper()
	closeGit(t, c.worker.Repository, "worktree", "remove", "--", c.worker.Worktree.Path)
}

func (c *crashedClose) deleteBranch(t *testing.T) {
	t.Helper()
	closeGit(t, c.worker.Repository, "update-ref", "-d", "refs/heads/"+c.worker.Worktree.Branch)
}

func (c *crashedClose) requireRecordUnchanged(t *testing.T) {
	t.Helper()
	if after := readRemovalBytes(t, c.stateDir, c.worker); string(after) != string(c.before) {
		t.Fatalf("the record changed:\n%s\n%s", c.before, after)
	}
}

func TestRecoveryBeforeGitKeepsTheWorktreeAndExplainsWhy(t *testing.T) {
	t.Parallel()
	c := newCrashedClose(t, nil)

	for range 2 {
		restarted := restartService(t, c.stateDir)
		if listed := archivedWorker(t, restarted, c.worker.ID); listed.WorktreeRemoved {
			t.Fatal("recovery marked an intact worktree as removed")
		}
		preview, err := restarted.PreviewCleanup(c.worker.ID)
		if err != nil || !strings.Contains(preview.Pending, "did not finish") {
			t.Fatalf("preview = %+v, %v", preview, err)
		}
	}
	if _, err := os.Stat(c.worker.Worktree.Path); err != nil {
		t.Fatalf("recovery removed the worktree: %v", err)
	}
	if !branchExists(t, c.worker.Repository, c.worker.Worktree.Branch) {
		t.Fatal("recovery removed the branch")
	}
	c.requireRecordUnchanged(t)
}

func TestRecoveryOfAHalfRemovedWorktreeKeepsEverythingAndNamesTheRegistration(t *testing.T) {
	t.Parallel()
	c := newCrashedClose(t, func(t *testing.T, c *crashedClose) {
		if err := os.RemoveAll(c.worker.Worktree.Path); err != nil {
			t.Fatal(err)
		}
	})

	restarted := restartService(t, c.stateDir)

	preview, err := restarted.PreviewCleanup(c.worker.ID)
	if err != nil || !strings.Contains(preview.Pending, "git worktree list") {
		t.Fatalf("preview = %+v, %v", preview, err)
	}
	if listed := archivedWorker(t, restarted, c.worker.ID); listed.WorktreeRemoved {
		t.Fatal("a registered worktree counts as removed")
	}
	if !branchExists(t, c.worker.Repository, c.worker.Worktree.Branch) {
		t.Fatal("recovery deleted a branch whose registration remains")
	}
	c.requireRecordUnchanged(t)
}

func TestRecoveryAfterTheRemovalFinishesTheAcceptedBranchStepOnce(t *testing.T) {
	t.Parallel()
	c := newCrashedClose(t, removeCheckoutStep)

	restarted := restartService(t, c.stateDir)

	if branchExists(t, c.worker.Repository, c.worker.Worktree.Branch) {
		t.Fatal("the accepted branch step was not finished")
	}
	record := loadRemoval(t, restarted, c.worker)
	if !record.Removed || !record.BranchRemoved || record.Accepted.Operation != "op-crashed" {
		t.Fatalf("record = %+v", record)
	}
	if listed := archivedWorker(t, restarted, c.worker.ID); !listed.WorktreeRemoved {
		t.Fatal("the removed worktree is not marked")
	}
	done := readRemovalBytes(t, c.stateDir, c.worker)
	restartService(t, c.stateDir)
	if again := readRemovalBytes(t, c.stateDir, c.worker); string(again) != string(done) {
		t.Fatal("a second recovery changed the finished record")
	}
}

func removeCheckoutStep(t *testing.T, c *crashedClose) { c.removeCheckout(t) }

func TestRecoveryAfterTheBranchWasDeletedOnlyRecordsIt(t *testing.T) {
	t.Parallel()
	c := newCrashedClose(t, func(t *testing.T, c *crashedClose) {
		c.removeCheckout(t)
		c.deleteBranch(t)
	})

	restarted := restartService(t, c.stateDir)

	record := loadRemoval(t, restarted, c.worker)
	if !record.Removed || !record.BranchRemoved {
		t.Fatalf("record = %+v", record)
	}
}

func TestRecoveryNeverDeletesABranchThatAdvancedAfterTheAcceptance(t *testing.T) {
	t.Parallel()
	c := newCrashedClose(t, func(t *testing.T, c *crashedClose) {
		c.removeCheckout(t)
		closeGit(t, c.worker.Repository, "commit", "-q", "--allow-empty", "-m", "Work after the acceptance")
		closeGit(t, c.worker.Repository, "update-ref", "refs/heads/"+c.worker.Worktree.Branch, "HEAD")
	})
	moved := closeGit(t, c.worker.Repository, "rev-parse", "refs/heads/"+c.worker.Worktree.Branch)

	restarted := restartService(t, c.stateDir)

	if tip := closeGit(t, c.worker.Repository, "rev-parse", "refs/heads/"+c.worker.Worktree.Branch); tip != moved {
		t.Fatalf("the branch is at %s, want %s", tip, moved)
	}
	record := loadRemoval(t, restarted, c.worker)
	if record.BranchRemoved || !strings.Contains(record.BranchKept, "moved") {
		t.Fatalf("record = %+v", record)
	}
	preview, err := restarted.PreviewCleanup(c.worker.ID)
	if err != nil || !strings.Contains(preview.Pending, "was kept") {
		t.Fatalf("preview = %+v, %v", preview, err)
	}
}

func TestRecoveryNeverDeletesABranchAnotherCheckoutUses(t *testing.T) {
	t.Parallel()
	foreign := filepath.Join(t.TempDir(), "foreign")
	c := newCrashedClose(t, func(t *testing.T, c *crashedClose) {
		c.removeCheckout(t)
		closeGit(t, c.worker.Repository, "worktree", "add", "-q", foreign, c.worker.Worktree.Branch)
	})

	restarted := restartService(t, c.stateDir)

	if !branchExists(t, c.worker.Repository, c.worker.Worktree.Branch) {
		t.Fatal("recovery deleted a branch another checkout has checked out")
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Fatalf("the foreign checkout is gone: %v", err)
	}
	// Once another checkout holds the branch, the step is closed for good: a
	// later detach must not make the service delete it.
	if record := loadRemoval(t, restarted, c.worker); record.BranchRemoved || !strings.Contains(record.BranchKept, "checked out") {
		t.Fatalf("record = %+v", record)
	}
	closeGit(t, foreign, "switch", "-q", "--detach")
	restartService(t, c.stateDir)
	if !branchExists(t, c.worker.Repository, c.worker.Worktree.Branch) {
		t.Fatal("a later restart deleted the branch after the other checkout let go of it")
	}
}

func TestRecoveryNeverDeletesTheBranchOfAReviewedCleanup(t *testing.T) {
	t.Parallel()
	c := newCrashedClose(t, func(t *testing.T, c *crashedClose) {
		c.before = writeRemovalRecord(t, c.stateDir, c.worker, acceptedRecord(t, c.worker, removalByCleanup, false))
		c.removeCheckout(t)
	})

	restartService(t, c.stateDir)

	if !branchExists(t, c.worker.Repository, c.worker.Worktree.Branch) {
		t.Fatal("recovery deleted a branch the reviewed cleanup had no right to delete")
	}
	c.requireRecordUnchanged(t)
}

func TestRecoveryHoldsALegacyRecordWithoutProof(t *testing.T) {
	t.Parallel()
	c := newCrashedClose(t, func(t *testing.T, c *crashedClose) {
		c.before = writeRemovalRecord(t, c.stateDir, c.worker, worktreeRemoval{Worktree: *c.worker.Worktree})
	})

	restarted := restartService(t, c.stateDir)

	preview, err := restarted.PreviewCleanup(c.worker.ID)
	if err != nil || !strings.Contains(preview.Pending, "without an accepted action") {
		t.Fatalf("preview = %+v, %v", preview, err)
	}
	c.removeCheckout(t)
	restartService(t, c.stateDir)
	if !branchExists(t, c.worker.Repository, c.worker.Worktree.Branch) {
		t.Fatal("recovery deleted a branch for a record without proof")
	}
	c.requireRecordUnchanged(t)
}

func TestHistoryCheckReadsAnOpenRemovalWithoutChangingIt(t *testing.T) {
	t.Parallel()
	c := newCrashedClose(t, removeCheckoutStep)

	if _, err := CheckHistory(c.stateDir); err != nil {
		t.Fatal(err)
	}

	if !branchExists(t, c.worker.Repository, c.worker.Worktree.Branch) {
		t.Fatal("the history check deleted the branch")
	}
	c.requireRecordUnchanged(t)
}

func TestARecordIsCompletedOnlyByItsOwnOperation(t *testing.T) {
	t.Parallel()
	c := newCrashedClose(t, nil)
	service := restartService(t, c.stateDir)

	err := service.updateWorktreeRemoval(c.worker, "another-operation", func(record *worktreeRemoval) { record.Removed = true })

	if err == nil {
		t.Fatal("another operation completed the record")
	}
	c.requireRecordUnchanged(t)
}

func (c *crashedClose) branch() string { return c.worker.Worktree.Branch }

func requireBranchKept(t *testing.T, c *crashedClose, service *Service, reason string) {
	t.Helper()
	if !branchExists(t, c.worker.Repository, c.branch()) {
		t.Fatal("recovery deleted a branch it could not prove to be the inspected one")
	}
	if record := loadRemoval(t, service, c.worker); record.BranchRemoved || !strings.Contains(record.BranchKept, reason) {
		t.Fatalf("record = %+v, want the branch kept because of %q", record, reason)
	}
}

func TestRecoveryKeepsABranchRecreatedAtTheSameCommit(t *testing.T) {
	t.Parallel()
	c := newCrashedClose(t, func(t *testing.T, c *crashedClose) {
		c.removeCheckout(t)
		c.deleteBranch(t)
		closeGit(t, c.worker.Repository, "branch", c.branch(), c.worker.Worktree.BaseCommit)
	})

	requireBranchKept(t, c, restartService(t, c.stateDir), "replaced or changed")
}

func TestRecoveryKeepsABranchThatWasResetToTheAcceptedCommit(t *testing.T) {
	t.Parallel()
	c := newCrashedClose(t, func(t *testing.T, c *crashedClose) {
		c.removeCheckout(t)
		closeGit(t, c.worker.Repository, "commit", "-q", "--allow-empty", "-m", "Lost work")
		closeGit(t, c.worker.Repository, "update-ref", "refs/heads/"+c.branch(), "HEAD")
		closeGit(t, c.worker.Repository, "update-ref", "refs/heads/"+c.branch(), c.worker.Worktree.BaseCommit)
	})
	if tip := closeGit(t, c.worker.Repository, "rev-parse", "refs/heads/"+c.branch()); tip != c.worker.Worktree.BaseCommit {
		t.Fatalf("fixture: the branch is at %s", tip)
	}

	requireBranchKept(t, c, restartService(t, c.stateDir), "changed")
}

func TestRecoveryKeepsABranchAtTheSameTipThatGotAStash(t *testing.T) {
	t.Parallel()
	c := newCrashedClose(t, func(t *testing.T, c *crashedClose) {
		c.removeCheckout(t)
		repo := c.worker.Repository
		if err := os.WriteFile(filepath.Join(repo, "stashed.txt"), []byte("one"), 0o600); err != nil {
			t.Fatal(err)
		}
		closeGit(t, repo, "add", "stashed.txt")
		closeGit(t, repo, "commit", "-q", "-m", "Track a file")
		if err := os.WriteFile(filepath.Join(repo, "stashed.txt"), []byte("two"), 0o600); err != nil {
			t.Fatal(err)
		}
		stash := closeGit(t, repo, "stash", "create")
		closeGit(t, repo, "stash", "store", "-m", "On "+c.branch()+": stranded", stash)
	})

	// The stash does not touch the branch's own files; only the stash check sees it.
	requireBranchKept(t, c, restartService(t, c.stateDir), "stash")
}

func runOf(t *testing.T, service *Service, workerID string) *workerRun {
	t.Helper()
	service.mu.Lock()
	defer service.mu.Unlock()
	run, err := service.workerLocked(workerID)
	if err != nil {
		t.Fatal(err)
	}

	return run
}

func TestAFailedBranchStepChangesNothingAndTheNextTryFinishesIt(t *testing.T) {
	t.Parallel()
	c := newCrashedClose(t, nil)
	service := restartService(t, c.stateDir)
	c.removeCheckout(t)
	record := loadRemoval(t, service, c.worker)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()

	service.finishRemovalBranch(canceled, c.worker, *record)

	if !branchExists(t, c.worker.Repository, c.branch()) {
		t.Fatal("a failed step deleted the branch")
	}
	c.requireRecordUnchanged(t)

	run := runOf(t, service, c.worker.ID)
	service.resumeAcceptedRemoval(run)
	service.resumeAcceptedRemoval(run)
	if branchExists(t, c.worker.Repository, c.branch()) {
		t.Fatal("the retry did not finish the accepted step")
	}
	if done := loadRemoval(t, service, c.worker); !done.BranchRemoved || !done.Removed {
		t.Fatalf("record = %+v", done)
	}
}

func TestAFailedRecordWriteAfterTheDeletionNeverMakesARecreatedBranchDeletable(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root can write to a read-only directory")
	}
	c := newCrashedClose(t, nil)
	service := restartService(t, c.stateDir)
	c.removeCheckout(t)
	if err := os.Chmod(c.stateDir, 0o500); err != nil {
		t.Fatal(err)
	}
	restore := func() {
		if err := os.Chmod(c.stateDir, 0o700); err != nil {
			t.Error(err)
		}
	}
	defer restore()

	service.resumeAcceptedRemoval(runOf(t, service, c.worker.ID))

	restore()
	if branchExists(t, c.worker.Repository, c.branch()) {
		t.Fatal("the accepted deletion did not run")
	}
	c.requireRecordUnchanged(t)
	closeGit(t, c.worker.Repository, "branch", c.branch(), c.worker.Worktree.BaseCommit)

	restarted := restartService(t, c.stateDir)

	requireBranchKept(t, c, restarted, "")
}

func TestRecoveryKeepsABranchWithInvalidRemovalAuthority(t *testing.T) {
	t.Parallel()
	c := newCrashedClose(t, func(t *testing.T, c *crashedClose) {
		c.removeCheckout(t)
		record := acceptedRecord(t, c.worker, removalByCleanup, true)
		c.before = writeRemovalRecord(t, c.stateDir, c.worker, record)
	})

	requireBranchKept(t, c, restartService(t, c.stateDir), "does not authorize")
}

func TestAcceptedBranchRemovalKeepsAnotherRepository(t *testing.T) {
	t.Parallel()
	c := newCrashedClose(t, func(t *testing.T, c *crashedClose) { c.removeCheckout(t) })
	foreign := filepath.Join(t.TempDir(), "foreign")
	closeGit(t, filepath.Dir(foreign), "clone", "--quiet", c.worker.Repository, foreign)
	closeGit(t, foreign, "branch", c.branch(), c.worker.Worktree.BaseCommit)
	record := acceptedRecord(t, c.worker, removalByClose, true)

	removed, kept, err := removeAcceptedBranch(t.Context(), foreign, c.worker.Worktree, record.Accepted)
	if err != nil || removed || !strings.Contains(kept, "no longer matches") {
		t.Fatalf("removed = %t, kept = %q, err = %v", removed, kept, err)
	}
	if !branchExists(t, foreign, c.branch()) || !branchExists(t, c.worker.Repository, c.branch()) {
		t.Fatal("an unrelated repository or the original branch was changed")
	}
}

func TestRecoveryKeepsABranchAfterAFailedRemovalAndManualCheckoutRemoval(t *testing.T) {
	t.Parallel()
	c := newCrashedClose(t, func(t *testing.T, c *crashedClose) {
		record := acceptedRecord(t, c.worker, removalByClose, true)
		record.Failed = true
		c.before = writeRemovalRecord(t, c.stateDir, c.worker, record)
		c.removeCheckout(t)
	})

	restarted := restartService(t, c.stateDir)
	if !branchExists(t, c.worker.Repository, c.branch()) {
		t.Fatal("an earlier failed operation deleted a manually removed checkout's branch")
	}
	if note := restarted.removalNote(c.worker); !strings.Contains(note, "accepted removal failed") {
		t.Fatalf("removal note = %q", note)
	}
	c.requireRecordUnchanged(t)
}

func TestCleanupPreviewExplainsAnUnreadableRemovalRecord(t *testing.T) {
	t.Parallel()
	service, worker := startFinishedWriter(t, initStartupTestRepository(t), nil)
	path := filepath.Join(service.stateDir, worktreeRemovalFilename(worker.ID))
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	preview, err := service.PreviewCleanup(worker.ID)
	if err != nil || !strings.Contains(preview.Pending, "removal record cannot be read") {
		t.Fatalf("preview = %+v, err = %v", preview, err)
	}
}
