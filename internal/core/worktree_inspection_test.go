package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestWorktreeInspectionBlocksAcceptanceUntilSettlement(t *testing.T) {
	f := startWithCheck(t, []string{"make verify"}, ReviewerOptions{}, nil)
	f.writer.reply <- "Done."
	id := f.receipt.RequestID
	f.wait(id)
	inspect := func() RequestChanges { return inspectChanges(t, f.Service, id, false) }
	original := inspect()
	if !original.Acceptance.Ready {
		t.Fatalf("clean checked checkout: %+v", original.Acceptance)
	}

	var sweeps atomic.Int32
	var confirmed atomic.Bool
	f.mu.Lock()
	run, err := f.workerLocked(f.receipt.WorkerID)
	if err != nil {
		f.mu.Unlock()
		t.Fatal(err)
	}
	run.addLeftoversLocked(func(context.Context) error {
		sweeps.Add(1)
		if !confirmed.Load() {
			return errors.New("unknown process ownership")
		}
		return nil
	})
	f.mu.Unlock()

	assertHeld := func() {
		t.Helper()
		got := inspect()
		r := got.Worktree.Recovery
		if r == nil || r.Hold == "" || r.Head != original.Worktree.Revision.Head || r.Path != f.checkout ||
			r.CurrentBranch != original.Worktree.Branch || got.Acceptance.Ready || got.Acceptance.CheckMatch != "unverified" ||
			got.FinishMatch != "unverified" || got.Acceptance.NextAction != inspectHeldWorktree {
			t.Fatalf("held evidence: %+v, recovery %+v", got.Acceptance, r)
		}
		status, err := f.InspectRequestStatus(t.Context(), id)
		if err != nil || status.WorktreeRecovery == nil || *status.WorktreeRecovery != *r || status.AckID != "" {
			t.Fatalf("status: %+v, recovery %+v, error %v", status.Request, status.WorktreeRecovery, err)
		}
	}
	assertHeld()
	assertHeld()
	if sweeps.Load() != 0 {
		t.Fatal("reading evidence called settlement")
	}
	if err := f.settleWorktree(t.Context(), run, nil); err == nil {
		t.Fatal("unconfirmed process was settled")
	}
	assertHeld()

	// Settlement releases the hold, but the inspected revision still has
	// to match the checked one.
	gitFixture(t, f.checkout, "commit", "--allow-empty", "-m", "New revision")
	confirmed.Store(true)
	if err := f.settleWorktree(t.Context(), run, nil); err != nil {
		t.Fatal(err)
	}
	current := inspect()
	if current.Worktree.Recovery.Hold != "" || current.Acceptance.Ready || current.Acceptance.CheckMatch != "stale" ||
		current.Worktree.Revision.Head == original.Worktree.Revision.Head || sweeps.Load() != 2 {
		t.Fatalf("after settlement: %+v %+v", current.Acceptance, current.Worktree.Recovery)
	}
}

func TestWorktreeInspectionReportsPendingGitWithoutRepair(t *testing.T) {
	f := startWithCheck(t, []string{"make verify"}, ReviewerOptions{}, nil)
	f.writer.reply <- "Done."
	id := f.receipt.RequestID
	f.wait(id)
	initial := inspectChanges(t, f.Service, id, false)
	if !initial.Acceptance.Ready {
		t.Fatalf("before pending Git step: %+v", initial.Acceptance)
	}
	f.mu.Lock()
	tree := f.recoveryWorkerLocked(f.receipt.WorkerID).Worktree
	f.mu.Unlock()
	for _, pending := range []struct{ file, text string }{
		{"better-orchestrator-git/owner", "Git broker step is pending or interrupted"},
		{"MERGE_HEAD", "Git merge is unfinished"},
	} {
		t.Run(pending.file, func(t *testing.T) {
			marker := filepath.Join(tree.GitDir, pending.file)
			if err := os.MkdirAll(filepath.Dir(marker), 0700); err != nil {
				t.Fatal(err)
			}
			head := initial.Worktree.Revision.Head + "\n"
			if err := os.WriteFile(marker, []byte(head), 0600); err != nil {
				t.Fatal(err)
			}
			blocked := inspectChanges(t, f.Service, id, false)
			if blocked.Worktree.Recovery == nil || blocked.Worktree.Recovery.GitOperation != pending.text ||
				blocked.Acceptance.Ready || !slices.Contains(blocked.Acceptance.Blockers, pending.text) ||
				blocked.Acceptance.NextAction != inspectHeldWorktree {
				t.Fatalf("pending operation: %+v, recovery %+v", blocked.Acceptance, blocked.Worktree.Recovery)
			}
			if data, err := os.ReadFile(marker); err != nil || string(data) != head {
				t.Fatalf("inspection changed the marker: %q, %v", data, err)
			}
			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}
		})
	}
	fresh := inspectChanges(t, f.Service, id, false)
	if !fresh.Acceptance.Ready || fresh.Worktree.Revision != initial.Worktree.Revision ||
		strings.TrimSpace(gitFixture(t, f.checkout, "status", "--porcelain")) != "" {
		t.Fatalf("inspection changed the checkout: %+v", fresh)
	}
}

func TestWorktreeInspectionLeavesARealMergeConflictUntouched(t *testing.T) {
	repo := initStartupTestRepository(t)
	f := startWithCheckIn(t, t.TempDir(), repo, []string{"make verify"}, ReviewerOptions{}, nil)
	f.writer.reply <- "Done."
	id := f.receipt.RequestID
	f.wait(id)

	f.write("conflict.txt", "ours\n")
	gitFixture(t, f.checkout, "add", "conflict.txt")
	gitFixture(t, f.checkout, "commit", "-m", "Ours")
	head := gitFixture(t, f.checkout, "rev-parse", "HEAD")
	branch := gitFixture(t, f.checkout, "branch", "--show-current")
	if err := os.WriteFile(filepath.Join(repo, "conflict.txt"), []byte("theirs\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, repo, "add", "conflict.txt")
	gitFixture(t, repo, "commit", "-m", "Theirs")
	theirs := gitFixture(t, repo, "rev-parse", "HEAD")
	if _, err := gitOutput(t.Context(), f.checkout, "-c", "rerere.enabled=false", "merge", "--no-edit", theirs); err == nil {
		t.Fatal("expected a merge conflict")
	}
	index := gitFixture(t, f.checkout, "ls-files", "--unmerged")
	path := filepath.Join(f.checkout, "conflict.txt")
	conflict, err := os.ReadFile(path)
	if err != nil || index == "" || gitFixture(t, f.checkout, "rev-parse", "MERGE_HEAD") != theirs {
		t.Fatalf("fixture did not leave an unmerged index and merge head: %q, %v", index, err)
	}

	got := inspectChanges(t, f.Service, id, false)
	r := got.Worktree.Recovery
	const reason = "Git merge is unfinished"
	if r == nil || r.GitOperation != reason || r.Path != f.checkout || r.Branch != branch || r.CurrentBranch != branch ||
		r.Head != head || r.NextAction != inspectHeldWorktree || got.Acceptance.Ready ||
		!slices.Contains(got.Acceptance.Blockers, reason) || got.Acceptance.NextAction != inspectHeldWorktree {
		t.Fatalf("conflict evidence: %+v, recovery %+v", got.Acceptance, r)
	}
	status, err := f.InspectRequestStatus(t.Context(), id)
	if err != nil || status.WorktreeRecovery == nil || status.WorktreeRecovery.GitOperation != reason ||
		status.WorktreeRecovery.Head != head || status.WorktreeRecovery.NextAction != inspectHeldWorktree || status.AckID != "" {
		t.Fatalf("conflict status: %+v, error %v", status.WorktreeRecovery, err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(conflict) || gitFixture(t, f.checkout, "ls-files", "--unmerged") != index ||
		gitFixture(t, f.checkout, "rev-parse", "HEAD") != head || gitFixture(t, f.checkout, "rev-parse", "MERGE_HEAD") != theirs {
		t.Fatalf("inspection changed the merge conflict: %q, %v", after, err)
	}
}

func TestWorktreeInspectionDistinguishesWIPAtHeadFromDissolvedWIP(t *testing.T) {
	f, tree := cancelWriterFixture(t, worker.CommitAuto)
	base := gitFixture(t, tree.Path, "rev-parse", "HEAD")
	writeWIPFile(t, tree, "partial.txt", "keep this")
	_, outcome := cancelWriterAndRelease(t, f, func() {})
	inspect := func() RequestChanges {
		return inspectChanges(t, f.service, f.receipt.RequestID, false)
	}
	before := inspect()
	if before.Worktree.Recovery == nil || before.Worktree.Recovery.WIPCommit != outcome.Commit ||
		before.Worktree.Recovery.WIPState != "at_head" || before.Worktree.Recovery.Head != outcome.Commit {
		t.Fatalf("saved WIP: %+v", before.Worktree.Recovery)
	}

	meta := sandbox.GitMetadata{GitDir: tree.GitDir, CommonDir: tree.CommonDir, Branch: tree.Branch}
	result, err := sandbox.RunGit(t.Context(), "git reset --soft HEAD~1", tree.Path, meta)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("explicit WIP dissolution: %+v, %v", result, err)
	}
	after := inspect()
	if after.Worktree.Recovery == nil || after.Worktree.Recovery.WIPCommit != outcome.Commit ||
		after.Worktree.Recovery.WIPState != "not_at_head" || after.Worktree.Recovery.Head != base ||
		!slices.Contains(after.Worktree.Staged.Files, "partial.txt") || after.Acceptance.Ready {
		t.Fatalf("dissolved WIP: %+v", after)
	}
	if data, err := os.ReadFile(filepath.Join(tree.Path, "partial.txt")); string(data) != "keep this" || err != nil {
		t.Fatalf("dissolved WIP lost its file: %q, %v", data, err)
	}
}
