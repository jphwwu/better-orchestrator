package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommitWIPStagesEverythingExceptIgnoredFilesInOneCommit(t *testing.T) {
	tree := newTestWorktree(t)
	before := runGit(t, tree.checkout, "rev-parse", "HEAD")
	writeTestFile(t, filepath.Join(tree.checkout, ".gitignore"), "ignored.txt\n")
	writeTestFile(t, filepath.Join(tree.checkout, "ignored.txt"), "ignored\n")
	writeTestFile(t, filepath.Join(tree.checkout, "a.txt"), "staged\n")
	runGit(t, tree.checkout, "add", "a.txt")
	writeTestFile(t, filepath.Join(tree.checkout, "a.txt"), "final\n")
	writeTestFile(t, filepath.Join(tree.checkout, "dir", "new.txt"), "new\n")

	commit, err := CommitWIP(t.Context(), tree.checkout, tree.metadata, "WIP: it's \"quoted\" $(touch pwned) (canceled)")
	if err != nil {
		t.Fatal(err)
	}

	if head := runGit(t, tree.checkout, "rev-parse", "HEAD"); commit != head || head == before {
		t.Fatalf("CommitWIP = %q, HEAD = %s (before %s)", commit, head, before)
	}
	if parent := runGit(t, tree.checkout, "rev-parse", "HEAD^"); parent != before {
		t.Errorf("parent = %s, want %s", parent, before)
	}
	if subject := runGit(t, tree.checkout, "log", "-1", "--format=%s"); subject != "WIP: it's \"quoted\" $(touch pwned) (canceled)" {
		t.Errorf("subject = %q", subject)
	}
	if files := runGit(t, tree.checkout, "diff-tree", "--no-commit-id", "--name-only", "-r", "HEAD"); files != ".gitignore\na.txt\ndir/new.txt" {
		t.Errorf("committed files = %q", files)
	}
	if contents := runGit(t, tree.checkout, "show", "HEAD:a.txt"); contents != "final" {
		t.Errorf("committed a.txt = %q, want the final contents", contents)
	}
	if status := runGit(t, tree.checkout, "status", "--porcelain", "--ignored"); status != "!! ignored.txt" {
		t.Errorf("status after the commit = %q, want only the ignored file left", status)
	}
	if _, err := os.Stat(filepath.Join(tree.checkout, "pwned")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the message was expanded by a shell: %v", err)
	}
}

func TestCommitWIPWithoutChangesCommitsNothing(t *testing.T) {
	tree := newTestWorktree(t)
	before := runGit(t, tree.checkout, "rev-parse", "HEAD")
	writeTestFile(t, filepath.Join(tree.checkout, ".gitignore"), "ignored.txt\n")
	runGit(t, tree.checkout, "add", ".gitignore")
	runGit(t, tree.checkout, "commit", "-qm", "ignore")
	writeTestFile(t, filepath.Join(tree.checkout, "ignored.txt"), "ignored\n")
	before = runGit(t, tree.checkout, "rev-parse", "HEAD")

	commit, err := CommitWIP(t.Context(), tree.checkout, tree.metadata, "WIP: w (canceled)")

	if err != nil || commit != "" || runGit(t, tree.checkout, "rev-parse", "HEAD") != before {
		t.Fatalf("CommitWIP = %q, %v; HEAD changed to %s", commit, err, runGit(t, tree.checkout, "rev-parse", "HEAD"))
	}
}

func TestCommitWIPNeverCompletesAMergeInProgress(t *testing.T) {
	tree := newTestWorktree(t)
	tree.metadata.MergeBase = "refs/heads/main"
	writeTestFile(t, filepath.Join(tree.checkout, "a.txt"), "worker\n")
	runGit(t, tree.checkout, "commit", "-qam", "Worker change")
	writeTestFile(t, filepath.Join(tree.repository, "a.txt"), "base\n")
	runGit(t, tree.repository, "commit", "-qam", "Base change")
	result, err := RunGit(t.Context(), "git merge main", tree.checkout, tree.metadata)
	if err != nil || result.ExitCode != 1 {
		t.Fatalf("the fixture merge = %+v, %v, want a conflict", result, err)
	}
	before := runGit(t, tree.checkout, "rev-parse", "HEAD")
	if _, err := os.Stat(filepath.Join(tree.metadata.GitDir, "MERGE_HEAD")); err != nil {
		t.Fatalf("the fixture has no merge in progress: %v", err)
	}
	writeTestFile(t, filepath.Join(tree.checkout, "untracked.txt"), "keep me out of the index\n")

	commit, err := CommitWIP(t.Context(), tree.checkout, tree.metadata, "WIP: w (canceled)")

	if !errors.Is(err, ErrMergeInProgress) || commit != "" {
		t.Fatalf("CommitWIP = %q, %v, want ErrMergeInProgress", commit, err)
	}
	if head := runGit(t, tree.checkout, "rev-parse", "HEAD"); head != before {
		t.Errorf("HEAD moved to %s", head)
	}
	if _, err := os.Stat(filepath.Join(tree.metadata.GitDir, "MERGE_HEAD")); err != nil {
		t.Errorf("the merge was changed: %v", err)
	}
	if status := runGit(t, tree.checkout, "status", "--porcelain"); !strings.Contains(status, "?? untracked.txt") || strings.Contains(status, "A  untracked.txt") {
		t.Errorf("status = %q, want the untracked file left unstaged", status)
	}
}

func TestCommitWIPRefusesAWriterThatMustNotCommit(t *testing.T) {
	tree := newTestWorktree(t)
	before := runGit(t, tree.checkout, "rev-parse", "HEAD")
	writeTestFile(t, filepath.Join(tree.checkout, "new.txt"), "new\n")
	tree.metadata.NoCommit = true

	commit, err := CommitWIP(t.Context(), tree.checkout, tree.metadata, "WIP: w (canceled)")

	var refused *CommitRefusedError
	if !errors.As(err, &refused) || commit != "" || runGit(t, tree.checkout, "rev-parse", "HEAD") != before {
		t.Fatalf("CommitWIP = %q, %v, want a refusal and no commit", commit, err)
	}
	if status := runGit(t, tree.checkout, "status", "--porcelain"); status != "?? new.txt" {
		t.Errorf("status = %q, want the file untouched", status)
	}
}

func TestCommitWIPFailureLeavesTheIndexAndFilesAsTheyWere(t *testing.T) {
	tree := newTestWorktree(t)
	// A hook-free commit still needs an identity; without one it fails.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_AUTHOR_NAME", "")
	t.Setenv("GIT_AUTHOR_EMAIL", "")
	t.Setenv("GIT_COMMITTER_NAME", "")
	t.Setenv("GIT_COMMITTER_EMAIL", "")
	runGit(t, tree.repository, "config", "--unset", "user.name")
	runGit(t, tree.repository, "config", "--unset", "user.email")
	runGit(t, tree.repository, "config", "user.useConfigOnly", "true")
	writeTestFile(t, filepath.Join(tree.checkout, "new.txt"), "new\n")

	commit, err := CommitWIP(t.Context(), tree.checkout, tree.metadata, "WIP: w (canceled)")

	if err == nil || commit != "" || !strings.Contains(err.Error(), "git exited with code") {
		t.Fatalf("CommitWIP = %q, %v, want the commit's failure", commit, err)
	}
	t.Log(err)
	if status := runGit(t, tree.checkout, "status", "--porcelain"); status != "?? new.txt" {
		t.Errorf("status = %q, want the new file unstaged as before", status)
	}
	if _, statErr := os.Stat(filepath.Join(tree.metadata.GitDir, "index.lock")); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("index.lock stayed behind: %v", statErr)
	}
}
