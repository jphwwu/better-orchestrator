package core

import (
	"os"
	"path/filepath"
	"testing"
)

// A worktree rebuilt after a crash takes its branch tip as base commit when
// another ref contains it. That tip can be the worker's own commit, so its
// list of trusted commands must not count as the repository's.
func TestRestoredWorktreeDoesNotUseTheWorkersTrustedCommands(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	receipt, repo := startBlockedWritingWorker(t, stateDir)
	record := readWorkerRecord(t, stateDir, receipt.RequestID)
	checkout := record.Worktree.Path

	// The worker commits its own list, and some other ref picks up the tip.
	if err := os.MkdirAll(filepath.Join(checkout, ".better-orchestrator"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, ".better-orchestrator", "trusted-commands"), []byte("make check *\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "-A"},
		{"-c", "user.name=Worker", "-c", "user.email=worker@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "Trust make"},
	} {
		if _, err := gitOutput(t.Context(), checkout, args...); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := gitOutput(t.Context(), repo, "tag", "picked-up", record.Worktree.Branch); err != nil {
		t.Fatal(err)
	}

	restoredService := &Service{context: t.Context(), requestState: newRequestState(stateDir)}
	record.Worktree = nil
	tree, _ := restoredService.leftoverStartWorktree(record)
	if tree == nil {
		t.Fatal("the leftover worktree was not rebuilt")
	}
	tip, err := gitOutput(t.Context(), checkout, "rev-parse", "HEAD")
	if err != nil || tree.BaseCommit != tip {
		t.Fatalf("precondition: base commit %s, tip %s (%v)", tree.BaseCommit, tip, err)
	}

	record.Worktree = tree
	list, err := committedTrustedCommands(t.Context(), record, checkout)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Patterns) != 0 || list.Digest != "" {
		t.Errorf("the worker's own list counted as the repository's: %+v", list)
	}
}
