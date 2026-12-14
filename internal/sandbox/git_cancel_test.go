package sandbox

import (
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

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ready := filepath.Join(t.TempDir(), "ready")
			_, err := fixtureGitCommand(t, tree, "git commit -m 'Add one'", func(_ string, args []string) *exec.Cmd {
				if !slices.Contains(args, "commit") {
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
				script := `trap "" TERM; ` + test.script + `; : > "$GIT_INDEX_FILE.lock"; : > "$0"; exec sleep 30`
				return exec.CommandContext(ctx, "/bin/sh", append([]string{"-c", script, ready}, args...)...)
			})
			t.Logf("the killed step = %v", err)

			for _, lock := range []string{"index.lock", "index.lock.lock"} {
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
