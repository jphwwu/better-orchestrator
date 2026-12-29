package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Block exactly one Git call on a pipe. Expire the budget
// only after that call has started, independent of how fast the host runs.
func interruptCloseGit(t *testing.T, service *Service, writer Worker, match string, whileBlocked func()) CloseResult {
	t.Helper()
	calls := interceptGit(t, fmt.Sprintf(`
case "$*" in *"%s"*)
	if [ ! -e "$CALLS" ]; then
		{ : > "$CALLS"; read line; } < "$CALLS.pipe"
		exit 1
	fi ;;
esac`, match))
	if err := syscall.Mkfifo(calls+".pipe", 0600); err != nil {
		t.Fatal(err)
	}
	// EOF releases the fixture even if a regression prevents cancellation
	// from reaching Git, or the test exits inside whileBlocked.
	pipe, err := os.OpenFile(calls+".pipe", os.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer pipe.Close()
	ctx, expire := context.WithCancelCause(t.Context())
	defer expire(nil)
	type answer struct {
		result CloseResult
		err    error
	}
	finished := make(chan answer, 1)
	go func() {
		result, err := service.CloseWorkerResult(ctx, writer.ID, false)
		finished <- answer{result, err}
	}()
	waitUntil(t, match, func() bool {
		_, err := os.Stat(calls)
		return err == nil
	})
	whileBlocked()
	expire(context.DeadlineExceeded)
	var result CloseResult
	select {
	case reply := <-finished:
		if reply.err != nil {
			t.Fatal(reply.err)
		}
		result = reply.result
	case <-time.After(5 * time.Second):
		t.Fatalf("close did not stop after interrupting git %s", match)
	}
	for _, part := range []string{"Overall cleanup deadline", match, "retrying close"} {
		if !strings.Contains(result.Message, part) {
			t.Fatalf("close result = %+v, want %q", result, part)
		}
	}
	return result
}

// Check the checkout, registration and actual ref independently of the
// service's removal record. Only a missing ref counts as absent.
func requireCloseState(t *testing.T, writer Worker, checkout, branch bool) {
	t.Helper()
	tree := writer.Worktree
	for _, path := range []string{tree.Path, tree.GitDir} {
		_, err := os.Lstat(path)
		if checkout && err != nil || !checkout && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected %s present = %t, got %v", path, checkout, err)
		}
	}
	registered, err := worktreeRegisteredAt(t.Context(), writer.Repository, tree.Path)
	if err != nil || registered != checkout {
		t.Fatalf("registration = %t, %v, want %t", registered, err, checkout)
	}
	_, err = gitOutput(t.Context(), writer.Repository, "show-ref", "--exists", "refs/heads/"+tree.Branch)
	if branch && err != nil || !branch && !exitedWith(err, 2) {
		t.Fatalf("expected branch present = %t, got %v", branch, err)
	}
}

func TestCloseStopsDuringMergeProofAndRechecksLocalWork(t *testing.T) {
	repo := initMergedRepository(t)
	service, writer := startFinishedWriter(t, repo, twoCommits)
	closeGit(t, repo, "merge", "-q", "--no-ff", "-m", "Merge", writer.Worktree.Branch)
	publish(t, repo, "HEAD")
	first := interruptCloseGit(t, service, writer, "merge-base --is-ancestor", func() {
		requireCloseState(t, writer, true, true)
		other := closeWriterFor(t, service, writer)
		if other.WorktreeRemoved || other.BranchRemoved || other.WorktreeKept != "" || !strings.Contains(other.CleanupUnconfirmed, "being removed") {
			t.Fatalf("concurrent result = %+v", other)
		}
	})
	requireUnconfirmedClose(t, service, writer, first, "merge-base", true)
	if record, err := service.loadWorktreeRemoval(writer); err != nil || record != nil {
		t.Fatalf("unexpected acceptance = %+v, %v", record, err)
	}

	file := filepath.Join(writer.Worktree.Path, "later.log")
	if err := os.WriteFile(file, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	requireWorktreeKept(t, service, writer, closeWriterFor(t, service, writer), "ignored files")
	if data, err := os.ReadFile(file); err != nil || string(data) != "keep" {
		t.Fatalf("new work = %q, %v", data, err)
	}
}

func TestCloseStopsOnPartialOrSlowProcessListing(t *testing.T) {
	repo := initMergedRepository(t)
	service, writer := startFinishedWriter(t, repo, twoCommits)
	closeGit(t, repo, "merge", "-q", "--ff-only", writer.Worktree.Branch)
	publish(t, repo, "HEAD")
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := syscall.Mkfifo(filepath.Join(dir, "wait"), 0600); err != nil {
		t.Fatal(err)
	}
	list := filepath.Join(dir, "lsof")
	// The first probe succeeds. The final one prints a plausible listing
	// before blocking. On retry it exits unsuccessfully with partial output.
	script := `#!/bin/sh
printf 'p123\ncfixture\nn/elsewhere\n'
if [ ! -e "$0.first" ]; then : > "$0.first"; exit 0; fi
if [ ! -e "$0.blocked" ]; then
	: > "$0.blocked"
	read line < "$(dirname "$0")/wait"
fi
exit 1
`
	if err := os.WriteFile(list, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	first := closeWriterFor(t, service, writer)
	requireWorktreeKept(t, service, writer, first, "process check limit")
	if strings.Contains(first.Message, "Overall cleanup deadline") || !strings.Contains(first.Message, "Retry close") {
		t.Fatalf("wrong deadline or no recovery advice: %s", first.Message)
	}
	if record := loadRemoval(t, service, writer); !record.Failed || record.Checked || record.Accepted.DeleteBranch {
		t.Fatalf("interrupted check authorized removal: %+v", record)
	}
	requireCloseState(t, writer, true, true)
	requireWorktreeKept(t, service, writer, closeWriterFor(t, service, writer), "lsof: exit status 1")
	if err := os.Remove(list); err != nil {
		t.Fatal(err)
	}
	requireMergedRemoval(t, writer, closeWriterFor(t, service, writer))
	requireCloseState(t, writer, false, false)
}

func TestCloseRetriesOnlyThePendingBranchOfASquash(t *testing.T) {
	repo := initMergedRepository(t)
	closeGit(t, repo, "checkout", "-q", "-b", "integration")
	writeAndCommit(t, repo, "base.txt", "integration work\n")
	service, writer := startFinishedWriter(t, repo, twoCommits)
	squashAndPublish(t, repo, writer.Worktree.Branch)
	first := interruptCloseGit(t, service, writer, "update-ref --no-deref --stdin", func() {
		requireCloseState(t, writer, false, true)
	})
	if !first.WorktreeRemoved || first.BranchRemoved || first.WorktreeKept != "" {
		t.Fatalf("partial removal = %+v", first)
	}
	requireCloseState(t, writer, false, true)
	before := loadRemoval(t, service, writer)
	if phase, _ := removalPhase(writer, before); phase != removalBranchPending {
		t.Fatalf("branch step not pending: %+v", before)
	}
	if _, err := service.CloseOwnedWorkerResult(t.Context(), writer.ID, "other"); !errors.Is(err, ErrWorkerCloseRefused) {
		t.Fatalf("foreign close = %v", err)
	}
	requireCloseState(t, writer, false, true)
	for range 2 {
		result := closeWriterFor(t, service, writer)
		if !result.WorktreeRemoved || !result.BranchRemoved || result.WorktreeKept != "" {
			t.Fatalf("retry = %+v", result)
		}
		requireCloseState(t, writer, false, false)
		if after := loadRemoval(t, service, writer); !after.BranchRemoved || after.Accepted.Operation != before.Accepted.Operation {
			t.Fatalf("retry changed the acceptance or did not finish: %+v", after)
		}
	}
}

func TestCloseAfterLostBranchConfirmationProtectsAReplacement(t *testing.T) {
	repo := initMergedRepository(t)
	service, writer := startFinishedWriter(t, repo, twoCommits)
	publish(t, repo, writer.Worktree.Branch)
	tip := closeGit(t, repo, "rev-parse", writer.Worktree.Branch)
	first := interruptCloseGit(t, service, writer, "show-ref --exists", func() {
		requireCloseState(t, writer, false, false)
	})
	if !first.WorktreeRemoved || first.BranchRemoved || first.CleanupUnconfirmed == "" || !strings.Contains(first.Message, "unconfirmed") {
		t.Fatalf("lost confirmation = %+v", first)
	}
	requireCloseState(t, writer, false, false)
	closeGit(t, repo, "branch", writer.Worktree.Branch, tip)
	if again := closeWriterFor(t, service, writer); !again.WorktreeRemoved || again.BranchRemoved {
		t.Fatalf("retry = %+v", again)
	}
	requireCloseState(t, writer, false, true)
}

func TestCloseRechecksPendingMergeProofAndRequiresFinalCheck(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy=%t", legacy), func(t *testing.T) {
			repo := initMergedRepository(t)
			service, writer := startFinishedWriter(t, repo, twoCommits)
			publish(t, repo, writer.Worktree.Branch)
			// Only the inclusion check after removal loses Git's reply.
			interceptGit(t, fmt.Sprintf(`
case "$*" in *"symbolic-ref --quiet refs/remotes/origin/main"*)
	if [ ! -d %q ] && [ ! -e "$CALLS" ]; then
		: > "$CALLS"
		exit 128
	fi ;;
esac`, writer.Worktree.Path))
			result := closeWriterFor(t, service, writer)
			if !result.WorktreeRemoved || result.BranchRemoved || !strings.Contains(result.Message, "kept branch") ||
				!strings.Contains(result.Message, "origin/main") || !strings.Contains(result.Message, "retrying close") {
				t.Fatalf("interrupted branch check = %+v", result)
			}
			requireCloseState(t, writer, false, true)
			record := loadRemoval(t, service, writer)
			if phase, _ := removalPhase(writer, record); phase != removalBranchPending {
				t.Fatalf("branch step is no longer pending: %+v", record)
			}
			want := "not merged into origin/main"
			if legacy {
				record.Checked = false
				writeRemovalRecord(t, service.stateDir, writer, *record)
				want = "No final check"
			} else {
				publish(t, repo, writer.Worktree.BaseCommit)
			}
			retry := closeWriterFor(t, service, writer)
			if retry.BranchRemoved || !strings.Contains(retry.Message, want) {
				t.Fatalf("retry = %+v, want %q", retry, want)
			}
			requireCloseState(t, writer, false, true)
		})
	}
}

func TestCloseInterruptedAtWorktreeRemovalRequiresFreshOwnership(t *testing.T) {
	repo := initMergedRepository(t)
	service, writer := startFinishedWriter(t, repo, twoCommits)
	publish(t, repo, writer.Worktree.Branch)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := service.CloseWorkerResult(ctx, writer.ID, false); !errors.Is(err, context.Canceled) || archivedWorker(t, service, writer.ID).Closed {
		t.Fatalf("already canceled close = %v, want no closure", err)
	}
	requireCloseState(t, writer, true, true)
	result := interruptCloseGit(t, service, writer, "worktree remove --", func() {
		requireCloseState(t, writer, true, true)
	})
	if result.WorktreeRemoved || result.BranchRemoved || result.WorktreeKept != "" || result.CleanupUnconfirmed == "" {
		t.Fatalf("interrupted Git removal reported a definite outcome: %+v", result)
	}
	requireCloseState(t, writer, true, true)
	if record := loadRemoval(t, service, writer); !record.Failed || record.Removed || record.BranchRemoved {
		t.Fatalf("interrupted removal = %+v", record)
	}

	owner := filepath.Join(writer.Worktree.GitDir, worktreeOwnerFile)
	if err := os.WriteFile(owner, []byte("another-worker"), 0600); err != nil {
		t.Fatal(err)
	}
	requireUnconfirmedClose(t, service, writer, closeWriterFor(t, service, writer), "ownership", true)
}

func requireUnconfirmedClose(t *testing.T, service *Service, writer Worker, result CloseResult, reason string, branchPresent bool) {
	t.Helper()
	if result.WorktreeRemoved || result.BranchRemoved || result.WorktreeKept != "" ||
		!strings.Contains(result.CleanupUnconfirmed, reason) || !strings.Contains(result.Message, reason) ||
		!strings.Contains(result.Message, "Cleanup unconfirmed for worktree "+writer.Worktree.Path) ||
		!strings.Contains(result.Message, "git worktree list") || strings.Contains(result.Message, "Kept its worktree") {
		t.Fatalf("close = %+v, want unconfirmed cleanup because of %q", result, reason)
	}
	requireCloseState(t, writer, true, branchPresent)
	if archivedWorker(t, service, writer.ID).WorktreeRemoved {
		t.Fatal("an unconfirmed close marked the worktree removed")
	}
}

func TestCloseDoesNotClaimAMissingBranchWasKept(t *testing.T) {
	t.Parallel()
	repo := initMergedRepository(t)
	service, writer := startFinishedWriter(t, repo, twoCommits)
	publish(t, repo, writer.Worktree.Branch)
	closeGit(t, repo, "update-ref", "-d", "refs/heads/"+writer.Worktree.Branch)
	requireCloseState(t, writer, true, false)
	requireUnconfirmedClose(t, service, writer, closeWriterFor(t, service, writer), "recorded branch is missing", false)
	if record, err := service.loadWorktreeRemoval(writer); err != nil || record != nil {
		t.Fatalf("unexpected acceptance = %+v, %v", record, err)
	}
	if data, err := os.ReadFile(filepath.Join(writer.Worktree.Path, "feature.txt")); err != nil || string(data) != "feature\n" {
		t.Fatalf("writer's file = %q, %v", data, err)
	}
}
