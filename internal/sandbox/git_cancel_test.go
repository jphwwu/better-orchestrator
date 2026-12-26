package sandbox

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// A Git that does not end on the cancel is killed, before or after it moved
// the branch, and cannot release its own lock. The step leaves no lock behind,
// and the WIP commit saves what is not committed yet.
func TestKilledGitLeavesNoLockAndLosesNoFile(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the WIP commit requires macOS")
	}
	for name, test := range map[string]struct {
		script  string
		commits []string
	}{
		"before the commit": {`:`, []string{"WIP: w (canceled)", ""}},
		"after the commit":  {`git "$@"`, []string{"WIP: w (canceled)", "Add one", ""}},
	} {
		t.Run(name, func(t *testing.T) {
			tree := newTestWorktree(t)
			test.commits[len(test.commits)-1] = runGit(t, tree.checkout, "log", "-1", "--format=%s")
			writeTestFile(t, filepath.Join(tree.checkout, "one.txt"), "one\n")
			runGit(t, tree.checkout, "add", "one.txt")
			writeTestFile(t, filepath.Join(tree.checkout, "two.txt"), "two\n")

			_, err := killedGit(t, tree, "git commit -m 'Add one'", test.script)
			t.Logf("the killed step = %v", err)

			for _, lock := range []string{"index.lock", brokerIndex + ".lock"} {
				if _, err := os.Lstat(filepath.Join(tree.metadata.GitDir, lock)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s stayed: %v", lock, err)
				}
			}
			if _, err := CommitWIP(t.Context(), tree.checkout, tree.metadata, "WIP: w (canceled)"); err != nil {
				t.Fatal(err)
			}
			got := strings.Split(runGit(t, tree.checkout, "log", "--format=%s"), "\n")
			if !slices.Equal(got, test.commits) {
				t.Errorf("commits = %q, want %q", got, test.commits)
			}
			if files := runGit(t, tree.checkout, "ls-tree", "--name-only", "HEAD", "one.txt", "two.txt"); files != "one.txt\ntwo.txt" {
				t.Errorf("the branch holds %q, want both files", files)
			}
			if status := runGit(t, tree.checkout, "status", "--porcelain"); status != "" {
				t.Errorf("status = %q", status)
			}
		})
	}
}

// A lock that was there before the step can belong to a live process.
func TestStepKeepsALockItDidNotMake(t *testing.T) {
	for _, name := range []string{"index.lock", "index.lock.lock"} {
		t.Run(name, func(t *testing.T) {
			tree := newTestWorktree(t)
			lock := filepath.Join(tree.metadata.GitDir, name)
			writeTestFile(t, lock, "")
			writeTestFile(t, filepath.Join(tree.checkout, "one.txt"), "one\n")
			if run, err := fixtureGitTransaction(t, tree, "git add one.txt"); err == nil && run.ExitCode == 0 {
				t.Errorf("git add = %+v, want it to fail on the lock", run)
			}
			if _, err := os.Lstat(lock); err != nil {
				t.Errorf("the lock of another process is gone: %v", err)
			}
		})
	}
}

// killedGit runs a commit command whose Git is killed (killingGit).
func killedGit(t *testing.T, tree testWorktree, command, script string) (GitRun, error) {
	t.Helper()
	return fixtureGitCommand(t, tree, command, killingGit(t, script))
}

// killingGit runs script in place of git commit, which then ignores the cancel
// that comes, leaves its lock and is killed.
func killingGit(t *testing.T, script string) func(string, []string) *exec.Cmd {
	return killingGitSubcommand(t, "commit", script)
}

func killingGitSubcommand(t *testing.T, subcommand, script string) func(string, []string) *exec.Cmd {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	ready := filepath.Join(t.TempDir(), "ready")
	return func(_ string, args []string) *exec.Cmd {
		if args[0] != subcommand {
			return exec.CommandContext(ctx, "git", args...)
		}
		go func() {
			for ctx.Err() == nil {
				if _, err := os.Stat(ready); err == nil {
					cancel()
				}
				time.Sleep(5 * time.Millisecond)
			}
		}()
		script := `trap "" TERM; ` + script + `; : > "$GIT_INDEX_FILE.lock"; : > "$0"; exec sleep 30`
		return exec.CommandContext(ctx, "/bin/sh", append([]string{"-c", script, ready}, args...)...)
	}
}

// git commit -a stages in the broker's private index. Without it the index of
// the worktree would undo the commit that was made, and the next plain commit
// would do that.
func TestKilledCommitLeavesTheIndexOfTheCommitItMade(t *testing.T) {
	plain, amend := "git commit -am 'Change a'", "git commit -a --amend --no-edit"
	for name, test := range map[string]struct {
		command, script, staged, notice string
		// prepare changes the branch before the step.
		prepare func(t *testing.T, tree testWorktree)
	}{
		"its own commit": {plain, `git "$@"`, "", "it had made the commit", nil},
		// Not what the step alone does, so nobody knows what the index holds.
		"another commit too":   {plain, `git "$@"; git commit -q --allow-empty -m other`, "a.txt", "does not belong to that commit", nil},
		"no commit":            {plain, `:`, "", "", nil},
		"amended first commit": {amend, `git "$@"`, "", "it had made the commit", nil},
		"amended later commit": {amend, `git "$@"`, "", "it had made the commit", func(t *testing.T, tree testWorktree) {
			runGit(t, tree.checkout, "commit", "-q", "--allow-empty", "-m", "Later")
		}},
		"amended merge": {amend, `git "$@"`, "", "it had made the commit", func(t *testing.T, tree testWorktree) {
			runGit(t, tree.repository, "commit", "-q", "--allow-empty", "-m", "Base change")
			runGit(t, tree.checkout, "merge", "-q", "--no-ff", "-m", "Merge the base", "main")
		}},
		// Looks like an amendment from the old tip's side only.
		"plain commit in place of the amendment": {amend, `git commit -q -m other`, "a.txt", "does not belong to that commit", nil},
		"merge without its second parent": {"git commit -am 'Merge'", `rm "$GIT_DIR/MERGE_HEAD"; git "$@"`, "a.txt", "does not belong to that commit", func(t *testing.T, tree testWorktree) {
			writeTestFile(t, filepath.Join(tree.repository, "b.txt"), "b\n")
			runGit(t, tree.repository, "add", "b.txt")
			runGit(t, tree.repository, "commit", "-q", "-m", "Base change")
			runGit(t, tree.checkout, "merge", "-q", "--no-ff", "--no-commit", "main")
			ours, theirs := runGit(t, tree.checkout, "rev-parse", "HEAD"), runGit(t, tree.repository, "rev-parse", "main")
			writeTestFile(t, filepath.Join(tree.metadata.GitDir, mergeParentsFile), ours+"\n"+theirs+"\n")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			tree := newTestWorktree(t)
			tree.metadata.MergeBase = "refs/heads/main"
			if test.prepare != nil {
				test.prepare(t, tree)
			}
			writeTestFile(t, filepath.Join(tree.checkout, "a.txt"), "changed here\n")
			run, err := killedGit(t, tree, test.command, test.script)
			if err != nil || run.ExitCode == 0 {
				t.Fatalf("the killed commit = %+v, %v", run, err)
			}
			staged := runGit(t, tree.checkout, "diff", "--cached", "--name-only")
			if (staged == "") != (test.staged == "") || !strings.Contains(staged, test.staged) {
				t.Errorf("staged = %q, want %q", staged, test.staged)
			}
			if test.notice != "" && !strings.Contains(run.Output, test.notice) || test.notice == "" && strings.Contains(run.Output, "Better Orchestrator") {
				t.Errorf("output = %q, want %q in it", run.Output, test.notice)
			}
			for _, lock := range []string{"index.lock", brokerIndex + ".lock"} {
				if _, err := os.Lstat(filepath.Join(tree.metadata.GitDir, lock)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s stayed: %v", lock, err)
				}
			}
		})
	}
}

// A WIP commit whose Git was killed after it had made it is a WIP commit like
// any other: named, recorded for the worker to dissolve, and its index is the
// worktree's. A commit another process made meanwhile is not claimed, although
// it has the same parent and the same files.
func TestKilledWIPCommitIsNamedAndRecorded(t *testing.T) {
	const message = "WIP: w (canceled)"
	for name, test := range map[string]struct {
		script string
		named  bool
	}{
		"made":                          {`git "$@"`, true},
		"made and another too":          {`git "$@"; git commit -q --allow-empty -m other`, false},
		"another one's message":         {`git commit -q -m other`, false},
		"another one's author":          {`GIT_AUTHOR_NAME=someone git commit -q -m 'WIP: w (canceled)'`, false},
		"another one's committer":       {`GIT_COMMITTER_EMAIL=someone@example.invalid git commit -q -m 'WIP: w (canceled)'`, false},
		"same message, author and tree": {`git show -s --format=%B "$6" | GIT_COMMITTER_DATE=2001-01-01T00:00:00Z git commit -q -F -`, false},
		"another one before the commit": {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			tree := newTestWorktree(t)
			writeTestFile(t, filepath.Join(tree.checkout, "a.txt"), "changed here\n")
			var output bytes.Buffer
			git := killingGitSubcommand(t, "update-ref", test.script)
			if test.script == "" {
				// Another process commits the same files while this step stages,
				// and the step fails before it starts its own commit.
				git = func(_ string, args []string) *exec.Cmd {
					if args[0] != "diff" {
						return exec.CommandContext(t.Context(), "git", args...)
					}
					return exec.CommandContext(t.Context(), "/bin/sh", "-c", `git commit -q -m "$0"; exit 7`, message)
				}
			}
			b := fixtureBroker(tree, &output, git)
			code, err := b.runStep(brokerStep{kind: commitWIP, args: []string{"commit", "--message", message}})
			if code != 0 || err != nil {
				t.Fatalf("step = %d, %v", code, err)
			}
			evidence, err := InspectWIPEvidence(tree.metadata.GitDir, tree.metadata.Branch)
			if err != nil {
				t.Fatal(err)
			}
			if !test.named {
				if b.wipCommit != "" || !b.wipUncertain || evidence.Commit != "" {
					t.Errorf("commit %q, uncertain %v, evidence %+v; want nothing claimed", b.wipCommit, b.wipUncertain, evidence)
				}
				return
			}
			head := runGit(t, tree.checkout, "rev-parse", "HEAD")
			if b.wipCommit != head || evidence.Commit != head || evidence.State != "verified" || b.wipUncertain || b.wipRecordErr != nil {
				t.Errorf("commit %q, evidence %+v, want %q; uncertain %v, %v", b.wipCommit, evidence, head, b.wipUncertain, b.wipRecordErr)
			}
			if status := runGit(t, tree.checkout, "status", "--porcelain"); status != "" {
				t.Errorf("status = %q", status)
			}
		})
	}
}

// The step that runs may finish, and the rest of the line does not start.
func TestStopLetsTheRunningStepFinishAndStartsNoOther(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the Git broker requires macOS")
	}
	tree := newTestWorktree(t)
	before := runGit(t, tree.checkout, "rev-parse", "HEAD")
	writeTestFile(t, filepath.Join(tree.checkout, "one.txt"), "one\n")
	next, stop := context.WithCancel(t.Context())
	defer stop()
	t.Cleanup(func() { duringStep = func() {} })
	duringStep = stop

	_, err := RunGitUntil(t.Context(), next, "git add one.txt && git commit -m 'Add one'", tree.checkout, tree.metadata)
	if err == nil || !strings.Contains(err.Error(), "ran 1 of the 2 commands") {
		t.Errorf("error = %v, want how far the line got", err)
	}
	if staged := runGit(t, tree.checkout, "diff", "--cached", "--name-only"); staged != "one.txt" {
		t.Errorf("staged = %q, want the result of the step that ran", staged)
	}
	if after := runGit(t, tree.checkout, "rev-parse", "HEAD"); after != before {
		t.Error("the commit started after the stop")
	}
}
