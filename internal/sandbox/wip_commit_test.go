package sandbox

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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

	var inProgress *InProgressError
	if !errors.As(err, &inProgress) || inProgress.Operation != "merge" || commit != "" {
		t.Fatalf("CommitWIP = %q, %v, want a merge in progress", commit, err)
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

func TestCommitWIPNeverCommitsInsideAnotherOperationInProgress(t *testing.T) {
	t.Run("conflicted cherry-pick", func(t *testing.T) {
		tree := newTestWorktree(t)
		runGit(t, tree.repository, "branch", "pick", "main")
		runGit(t, tree.repository, "checkout", "-q", "pick")
		writeTestFile(t, filepath.Join(tree.repository, "a.txt"), "pick\n")
		runGit(t, tree.repository, "commit", "-qam", "Pick this")
		runGit(t, tree.repository, "checkout", "-q", "main")
		writeTestFile(t, filepath.Join(tree.checkout, "a.txt"), "worker\n")
		runGit(t, tree.checkout, "commit", "-qam", "Worker change")
		pick := exec.Command("git", "-C", tree.checkout, "cherry-pick", "pick")
		pick.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_COMMITTER_NAME=F", "GIT_COMMITTER_EMAIL=f@x")
		if err := pick.Run(); err == nil {
			t.Fatal("the fixture cherry-pick did not conflict")
		}
		if _, err := os.Stat(filepath.Join(tree.metadata.GitDir, "CHERRY_PICK_HEAD")); err != nil {
			t.Fatalf("the fixture has no cherry-pick in progress: %v", err)
		}
		before := runGit(t, tree.checkout, "rev-parse", "HEAD")

		commit, err := CommitWIP(t.Context(), tree.checkout, tree.metadata, "WIP: w (canceled)")

		var inProgress *InProgressError
		if !errors.As(err, &inProgress) || inProgress.Operation != "cherry-pick" || commit != "" {
			t.Fatalf("CommitWIP = %q, %v, want a cherry-pick in progress", commit, err)
		}
		if runGit(t, tree.checkout, "rev-parse", "HEAD") != before || runGit(t, tree.checkout, "ls-files", "-u") == "" {
			t.Error("the cherry-pick was changed")
		}
	})

	for _, tc := range []struct{ operation, marker string }{
		{"revert", "REVERT_HEAD"}, {"rebase", "rebase-merge"}, {"rebase", "rebase-apply"}, {"bisect", "BISECT_LOG"},
	} {
		t.Run(tc.marker, func(t *testing.T) {
			tree := newTestWorktree(t)
			marker := filepath.Join(tree.metadata.GitDir, tc.marker)
			if strings.HasPrefix(tc.marker, "rebase") {
				writeTestFile(t, filepath.Join(marker, "head-name"), "x\n")
			} else {
				writeTestFile(t, marker, "x\n")
			}
			writeTestFile(t, filepath.Join(tree.checkout, "new.txt"), "new\n")

			operation, err := OperationInProgress(tree.metadata)

			if err != nil || operation != tc.operation {
				t.Errorf("OperationInProgress = %q, %v, want %q", operation, err, tc.operation)
			}
			if commit, err := CommitWIP(t.Context(), tree.checkout, tree.metadata, "WIP: w (canceled)"); commit != "" || err == nil {
				t.Errorf("CommitWIP = %q, %v, want a refusal", commit, err)
			}
		})
	}
}

func TestWIPInterruptionNamesTheTimeout(t *testing.T) {
	if err := wipInterruption(nil, time.Second); err != nil {
		t.Errorf("a quick failure = %v, want none", err)
	}
	if err := wipInterruption(nil, RunTimeout); !errors.Is(err, ErrWIPTimeout) || !strings.Contains(err.Error(), "longer than 1 minute") {
		t.Errorf("a slow failure = %v, want the timeout", err)
	}
	if err := wipInterruption(context.Canceled, time.Second); !errors.Is(err, ErrWIPInterrupted) {
		t.Errorf("a canceled context = %v, want the interruption", err)
	}
}

func TestWIPCommitStaysPublishedWhenGitCannotNameIt(t *testing.T) {
	tree := newTestWorktree(t)
	before := runGit(t, tree.checkout, "rev-parse", "HEAD")
	writeTestFile(t, filepath.Join(tree.checkout, "new.txt"), "new\n")
	var output bytes.Buffer
	lock := filepath.Join(tree.metadata.GitDir, "index.lock")
	b := gitBroker{
		checkout: tree.checkout, metadata: tree.metadata, output: &limitedWriter{&output},
		env: append(gitRunEnvironment(), "GIT_INDEX_FILE="+lock, "GIT_DIR="+tree.metadata.GitDir,
			"GIT_COMMON_DIR="+tree.metadata.CommonDir, "GIT_WORK_TREE="+tree.checkout,
			"GIT_CONFIG_NOSYSTEM=1", "HOME="+tree.private, "XDG_CONFIG_HOME="+tree.private),
		command: func(_ string, args []string) *exec.Cmd {
			if slices.Equal(args, []string{"rev-parse", "--verify", "HEAD"}) {
				return exec.CommandContext(t.Context(), "false")
			}
			return exec.CommandContext(t.Context(), "git", args...)
		},
	}

	code, err := b.runStep(brokerStep{kind: commitWIP, args: []string{"commit", "--message", "WIP: w (canceled)"}}, filepath.Join(tree.metadata.GitDir, "index"), lock)

	if code != 0 || err != nil || !b.wipCommitted || b.wipHeadErr == nil {
		t.Fatalf("runStep = %d, %v; committed %v, head error %v", code, err, b.wipCommitted, b.wipHeadErr)
	}
	if head := runGit(t, tree.checkout, "rev-parse", "HEAD"); head == before {
		t.Fatal("no commit was made")
	}
	if status := runGit(t, tree.checkout, "status", "--porcelain"); status != "" {
		t.Errorf("status = %q, want the index published with the commit", status)
	}
}
