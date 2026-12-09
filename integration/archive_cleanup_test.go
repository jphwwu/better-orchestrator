package integration

import (
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestArchiveWorktreeCleanupProtectsOtherSessionsAndRequiresFreshReview(t *testing.T) {
	startLog := filepath.Join(t.TempDir(), "worker-starts")
	wrapper := filepath.Join(filepath.Dir(startLog), "codex")
	script := "#!/bin/sh\nprintf 'started\\n' >> " + shellPath(startLog) + "\nexec " + shellPath(harnessCodexBinary(t)) + " \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_TEST_CODEX", wrapper)

	h := newHarness(t, http.HandlerFunc(scriptedReply))
	commitInitialFile(h)
	const ownerID = "archive-worktree"
	owner := connectSession(h, "Archived writing", "--session", ownerID)
	receipt := mcpJSON[testReceipt](h, owner, "start_worker", map[string]any{
		"repository": h.repo, "role": "writing", "task": "Retain the writing worker's conversation.",
	})
	if result := mcpJSON[core.Request](h, owner, "wait_for_reply", map[string]any{"request_id": receipt.RequestID}); result.Status != "completed" {
		t.Fatalf("writing request failed: %+v", result)
	}
	ownerInfo := mcpJSON[sessionInfo](h, owner, "session_info", struct{}{})
	tree := findWritingCheckout(t, mcpJSON[listedWorktrees](h, owner, "list_workers", struct{}{}), receipt.WorkerID)
	// A close removes a worktree that holds nothing, so a process of the user
	// keeps this one while the worker closes.
	holder := exec.Command("sleep", "600")
	holder.Dir = tree.Path
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		holder.Process.Kill()
		holder.Wait()
	})
	closed, err := local.UserClientFor(local.SessionInfo{StateDir: ownerInfo.StateDir}).CloseWorkerResult(h.context, receipt.WorkerID)
	if err != nil {
		t.Fatal(err)
	}
	if closed.WorktreeRemoved || !strings.Contains(closed.WorktreeKept, "working directory") {
		t.Fatalf("close result = %+v, want the worktree kept for the process in it", closed)
	}
	holder.Process.Kill()
	holder.Wait()

	terminal := openTerminal(h)
	terminal.expect(h.context, t, ctrlLabel("Y")+" archive")
	terminal.typeKeys(t, openArchiveKey)
	terminal.expect(h.context, t, "Enter open")
	terminal.typeKeys(t, "\r")
	terminal.expect(h.context, t, "Archived conversation")
	terminal.expect(h.context, t, "Retain the writing worker's conversation.")
	terminal.expect(h.context, t, "F6 cleanup")

	// The running owner routes cleanup through its TUI socket. A worker in
	// the shared service keeps the checkout protected after a clean review.
	terminal.typeKeys(t, previewCleanupKey)
	terminal.expect(h.context, t, "r Remove worktree")
	reviewer := cliJSON[testReceipt](h, "start", "--repo", tree.Path, "--task", "Use the retained worktree.")
	if result := cliJSON[testRequest](h, "wait", reviewer.RequestID); result.Status != "completed" {
		t.Fatalf("review request failed: %+v", result)
	}
	terminal.typeKeys(t, "r")
	terminal.expect(h.context, t, "Checkout is used by a worker in another session")
	if got := readFile(t, filepath.Join(tree.Path, "shared.txt")); got != "main" {
		t.Fatalf("retained checkout contents = %q", got)
	}

	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(ownerInfo.StateDir, "tui.sock")
	pollUntil(t, func() bool {
		_, err := os.Lstat(socket)
		return errors.Is(err, os.ErrNotExist)
	})
	offset := openCleanupAgain(t, h, terminal, "F6 cleanup")
	terminal.expectAfter(h.context, t, offset, "Checkout is used by a worker in another session")
	if err := local.UserClientFor(local.SessionInfo{StateDir: h.stateDir}).CloseWorker(h.context, reviewer.WorkerID); err != nil {
		t.Fatal(err)
	}

	// Review against stopped state, then resume the owner before confirming.
	offset = openCleanupAgain(t, h, terminal, "F6 cleanup")
	terminal.expectAfter(h.context, t, offset, tree.Branch)
	terminal.expectAfter(h.context, t, offset, "r Remove worktree")
	owner = connectSession(h, "Resumed writing", "--session", ownerID)
	mcpJSON[sessionInfo](h, owner, "session_info", struct{}{})
	terminal.typeKeys(t, "r")
	terminal.expectAfter(h.context, t, offset, "the archive session has a running owner")
	if _, err := os.Stat(tree.Path); err != nil {
		t.Fatalf("stale offline confirmation changed the checkout: %v", err)
	}

	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, func() bool {
		_, err := os.Lstat(socket)
		return errors.Is(err, os.ErrNotExist)
	})
	runtimeStarts := readFile(t, startLog)
	offset = openCleanupAgain(t, h, terminal, "F6 cleanup")
	terminal.expectAfter(h.context, t, offset, "r Remove worktree")

	ignored := filepath.Join(tree.Path, "ignored-notes.txt")
	if err := os.WriteFile(filepath.Join(h.repo, ".git", "info", "exclude"), []byte("ignored-notes.txt\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ignored, []byte("keep these notes"), 0600); err != nil {
		t.Fatal(err)
	}
	terminal.typeKeys(t, "r")
	terminal.expectAfter(h.context, t, offset, "Checkout has uncommitted files")
	if got := readFile(t, ignored); got != "keep these notes" {
		t.Fatalf("offline cleanup changed the ignored file: %q", got)
	}
	if err := os.Remove(ignored); err != nil {
		t.Fatal(err)
	}

	offset = openCleanupAgain(t, h, terminal, "F6 cleanup")
	terminal.expectAfter(h.context, t, offset, "r Remove worktree")
	terminal.typeKeys(t, "r")
	terminal.expectAfter(h.context, t, offset, "Worktree removed")
	for _, path := range []string{tree.Path, tree.GitDir, socket} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("path remains after offline cleanup at %s: %v", path, err)
		}
	}
	if got := readFile(t, startLog); got != runtimeStarts {
		t.Errorf("offline cleanup relaunched the worker runtime: starts before %q, after %q", runtimeStarts, got)
	}
	gitInCheckout(h, h.repo, "show-ref", "--verify", "refs/heads/"+tree.Branch)
	if entries := gitInCheckout(h, h.repo, "worktree", "list", "--porcelain"); strings.Contains(entries, tree.Path) {
		t.Errorf("removed checkout still registered:\n%s", entries)
	}

	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", h.stateDir)
	archived, err := local.Archive()
	if err != nil {
		t.Fatal(err)
	}
	for _, worker := range archived {
		if worker.Worker.ID == receipt.WorkerID && worker.Worker.WorktreeRemoved && worker.Requests[receipt.RequestID].Reply == reply {
			return
		}
	}
	t.Fatalf("archive lost the worktree removal or retained conversation: %+v", archived)
}
