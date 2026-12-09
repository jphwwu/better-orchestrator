package sandbox

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBrokerMergesCurrentBaseOnAssignedBranch(t *testing.T) {
	exerciseBaseMerge(t, func(t *testing.T, tree testWorktree, command string) (GitRun, error) {
		return RunGit(t.Context(), command, tree.checkout, tree.metadata)
	})
}

// Exercise the Git index transaction and parentage with a real Git executable
// in a fixture repository. TestBrokerMergesCurrentBaseOnAssignedBranch covers
// the independent Seatbelt boundary on a host that can install a profile.
func TestWorkerMergeIndexTransaction(t *testing.T) {
	exerciseBaseMerge(t, fixtureGitTransaction)
}

func fixtureGitTransaction(t *testing.T, tree testWorktree, command string) (GitRun, error) {
	t.Helper()
	var output bytes.Buffer
	lock := filepath.Join(tree.metadata.GitDir, "index.lock")
	b := gitBroker{
		checkout: tree.checkout, metadata: tree.metadata, output: &output,
		env: append(gitRunEnvironment(), "GIT_INDEX_FILE="+lock, "GIT_DIR="+tree.metadata.GitDir,
			"GIT_COMMON_DIR="+tree.metadata.CommonDir, "GIT_WORK_TREE="+tree.checkout,
			"GIT_CONFIG_NOSYSTEM=1", "HOME="+tree.private, "XDG_CONFIG_HOME="+tree.private),
		command: func(_ string, args []string) *exec.Cmd { return exec.CommandContext(t.Context(), "git", args...) },
	}
	steps, err := validatedBrokerSteps(command, Scope{Checkout: tree.checkout, GitWritePolicy: tree.metadata.GitWritePolicy})
	if err != nil {
		return GitRun{}, err
	}
	code, err := b.runStep(steps[0], filepath.Join(tree.metadata.GitDir, "index"), lock)
	return GitRun{Output: output.String(), ExitCode: code}, err
}

func exerciseBaseMerge(t *testing.T, run func(*testing.T, testWorktree, string) (GitRun, error)) {
	t.Helper()
	for _, outcome := range []string{"clean", "resolve", "abort", "base ahead"} {
		t.Run(outcome, func(t *testing.T) {
			tree := newTestWorktree(t)
			tree.metadata.MergeBase = "refs/heads/main"
			if outcome != "base ahead" {
				writeTestFile(t, filepath.Join(tree.checkout, "a.txt"), "worker\n")
				runGit(t, tree.checkout, "commit", "-qam", "Worker change")
			}
			before := runGit(t, tree.checkout, "rev-parse", "HEAD")

			path := "a.txt"
			if outcome == "clean" || outcome == "base ahead" {
				path = "another.txt"
			}
			writeTestFile(t, filepath.Join(tree.repository, path), "base\n")
			runGit(t, tree.repository, "add", path)
			runGit(t, tree.repository, "commit", "-qm", "Base change")
			base := runGit(t, tree.repository, "rev-parse", "main")
			broker := func(command string, want int) {
				t.Helper()
				result, err := run(t, tree, command)
				if err != nil || result.ExitCode != want {
					t.Fatalf("%s: %+v, %v", command, result, err)
				}
			}
			if outcome == "clean" || outcome == "base ahead" {
				broker("git merge main", 0)
			} else {
				broker("git merge main", 1)
				if got := runGit(t, tree.checkout, "rev-parse", "MERGE_HEAD"); got != base {
					t.Fatalf("MERGE_HEAD = %s", got)
				}
				if got := runGit(t, tree.checkout, "ls-files", "-u"); got == "" {
					t.Fatal("missing conflict stages")
				}
				if outcome == "abort" {
					broker("git merge --abort", 0)
					if got := runGit(t, tree.checkout, "rev-parse", "HEAD"); got != before {
						t.Errorf("abort moved HEAD to %s", got)
					}
					if got := runGit(t, tree.checkout, "status", "--porcelain"); got != "" {
						t.Errorf("abort left %q", got)
					}
					if _, err := os.Stat(filepath.Join(tree.metadata.GitDir, "MERGE_HEAD")); !os.IsNotExist(err) {
						t.Errorf("MERGE_HEAD after abort: %v", err)
					}
					return
				}
				writeTestFile(t, filepath.Join(tree.checkout, "a.txt"), "resolved\n")
				broker("git add a.txt", 0)
				broker("git commit", 0)
			}
			if got := runGit(t, tree.repository, "show", "-s", "--format=%P", tree.metadata.Branch); got != before+" "+base {
				t.Errorf("parents = %s", got)
			}
			if got := runGit(t, tree.repository, "rev-parse", "main"); got != base {
				t.Errorf("main moved to %s", got)
			}
		})
	}
}

func TestDeclinedCommandsPreserveTheIndexAndBranches(t *testing.T) {
	tree := newTestWorktree(t)
	tree.metadata.MergeBase = "refs/heads/main"
	runGit(t, tree.repository, "branch", "side")
	writeTestFile(t, filepath.Join(tree.checkout, "a.txt"), "unstaged")
	before := runGit(t, tree.checkout, "show-ref")
	for _, command := range []string{
		"git merge side", "git rebase main", "git cherry-pick main", "git merge main side",
		"git -c core.hooksPath=. merge main", "git --git-dir=../elsewhere merge main",
		"git rm ../outside", "git mv a.txt ../outside",
	} {
		line := "git add a.txt && " + command
		result, err := RunGit(t.Context(), line, tree.checkout, tree.metadata)
		message, code := GitBrokerReport(line, result, err)
		if code == 0 || !strings.Contains(message, "git commit -F <file in $TMPDIR>") || strings.Contains(message, "index.lock") {
			t.Errorf("%s: %s", command, message)
		}
	}
	if got := runGit(t, tree.checkout, "show-ref"); got != before {
		t.Errorf("references changed: %q", got)
	}
	if got := runGit(t, tree.checkout, "diff", "--cached", "--name-only"); got != "" {
		t.Errorf("refusal staged %q", got)
	}
}

func TestMergeRefusesADeletedBaseRegardlessOfSimilarBranchNames(t *testing.T) {
	tree := newTestWorktree(t)
	tree.metadata.MergeBase = "refs/heads/selected"
	runGit(t, tree.repository, "branch", "refs/heads/selected", "main")
	before := runGit(t, tree.checkout, "rev-parse", "HEAD")
	result, err := fixtureGitTransaction(t, tree, "git merge selected")
	if err == nil && result.ExitCode == 0 {
		t.Errorf("accepted missing base: %+v", result)
	}
	if got := runGit(t, tree.checkout, "rev-parse", "HEAD"); got != before {
		t.Errorf("branch moved to %s", got)
	}
}
