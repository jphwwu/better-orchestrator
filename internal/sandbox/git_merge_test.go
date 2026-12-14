package sandbox

import (
	"bytes"
	"context"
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
	return fixtureGitCommand(t, tree, command, func(_ string, args []string) *exec.Cmd { return exec.CommandContext(t.Context(), "git", args...) })
}

// fixtureBroker is a broker whose Git runs without Seatbelt.
func fixtureBroker(tree testWorktree, output *bytes.Buffer, start func(string, []string) *exec.Cmd) *gitBroker {
	return &gitBroker{
		checkout: tree.checkout, metadata: tree.metadata, output: &limitedWriter{output},
		env: append(gitRunEnvironment(), "GIT_INDEX_FILE="+filepath.Join(tree.metadata.GitDir, "index.lock"), "GIT_DIR="+tree.metadata.GitDir,
			"GIT_COMMON_DIR="+tree.metadata.CommonDir, "GIT_WORK_TREE="+tree.checkout,
			"GIT_CONFIG_NOSYSTEM=1", "HOME="+tree.private, "XDG_CONFIG_HOME="+tree.private),
		command: start,
		commandIn: func(ctx context.Context) func(string, []string) *exec.Cmd {
			return func(_ string, args []string) *exec.Cmd { return exec.CommandContext(ctx, "git", args...) }
		},
	}
}

func fixtureGitCommand(t *testing.T, tree testWorktree, command string, start func(string, []string) *exec.Cmd) (GitRun, error) {
	t.Helper()
	var output bytes.Buffer
	b := fixtureBroker(tree, &output, start)
	lock := filepath.Join(tree.metadata.GitDir, "index.lock")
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

func TestIncompleteMergeCanAbort(t *testing.T) {
	for _, outcome := range []string{"exit 1", "exit 1 before index update", "signal", "signal before index update"} {
		t.Run(outcome, func(t *testing.T) {
			tree := newTestWorktree(t)
			tree.metadata.MergeBase = "refs/heads/main"
			writeTestFile(t, filepath.Join(tree.repository, "a.txt"), "new value")
			writeTestFile(t, filepath.Join(tree.repository, "new.txt"), "new file")
			runGit(t, tree.repository, "add", ".")
			runGit(t, tree.repository, "commit", "-qm", "Base")
			writeTestFile(t, filepath.Join(tree.checkout, "unrelated"), "keep")
			result, err := fixtureGitCommand(t, tree, "git merge main", func(_ string, args []string) *exec.Cmd {
				if args[0] != "merge-recursive" {
					return exec.CommandContext(t.Context(), "git", args...)
				}
				script := `git "$@" && exit 1`
				if outcome == "exit 1 before index update" {
					script = `echo partial > a.txt && echo partial > new.txt && exit 1`
				}
				if outcome == "signal" {
					script = `printf "%9000s\n" progress && git "$@" && kill -TERM $$`
				}
				if outcome == "signal before index update" {
					script = `echo partial > a.txt && echo partial > new.txt && touch "$GIT_INDEX_FILE.lock" && kill -TERM $$`
				}
				return exec.CommandContext(t.Context(), "/bin/sh", append([]string{"-c", script, "fixture"}, args...)...)
			})
			if err != nil || result.ExitCode == 0 {
				t.Fatalf("merge: %+v, %v", result, err)
			}
			if strings.HasPrefix(outcome, "signal") && !strings.Contains(result.Output, "git merge --abort") {
				t.Errorf("signal guidance: %s", result.Output)
			}
			if got := runGit(t, tree.checkout, "rev-parse", "--verify", "MERGE_HEAD"); got != runGit(t, tree.checkout, "rev-parse", "main") {
				t.Fatalf("wrong pending merge: %s", got)
			}
			result, err = fixtureGitTransaction(t, tree, "git merge --abort")
			if err != nil || result.ExitCode != 0 {
				t.Fatalf("abort: %+v, %v", result, err)
			}
			if got := runGit(t, tree.checkout, "status", "--porcelain"); got != "?? unrelated" {
				t.Errorf("after abort: %q", got)
			}
		})
	}
}

func TestMergeIndexPublicationFailureLeavesNoMergeHead(t *testing.T) {
	for name, conflict := range map[string]bool{"clean": false, "conflict": true} {
		t.Run(name, func(t *testing.T) {
			tree := newTestWorktree(t)
			tree.metadata.MergeBase = "refs/heads/main"
			if conflict {
				writeTestFile(t, filepath.Join(tree.checkout, "a.txt"), "worker")
				runGit(t, tree.checkout, "commit", "-qam", "Worker")
			}
			before := runGit(t, tree.checkout, "rev-parse", "HEAD")
			writeTestFile(t, filepath.Join(tree.repository, "a.txt"), "base")
			runGit(t, tree.repository, "commit", "-qam", "Base")
			result, err := fixtureGitCommand(t, tree, "git merge main", func(_ string, args []string) *exec.Cmd {
				if args[0] != "merge-recursive" {
					return exec.CommandContext(t.Context(), "git", args...)
				}
				const script = `git "$@"; code=$?; mv "$GIT_DIR/index" "$GIT_DIR/old-index" && mkdir "$GIT_DIR/index" || exit 2; exit "$code"`
				return exec.CommandContext(t.Context(), "/bin/sh", append([]string{"-c", script, "fixture"}, args...)...)
			})
			if err == nil {
				t.Fatalf("expected publish failure: %+v", result)
			}
			if got := runGit(t, tree.repository, "rev-parse", tree.metadata.Branch); got != before {
				t.Errorf("published commit %s", got)
			}
			if _, err := os.Lstat(filepath.Join(tree.metadata.GitDir, "MERGE_HEAD")); !os.IsNotExist(err) {
				t.Errorf("pending merge: %v", err)
			}
		})
	}
}

func TestWorktreePathChangePreservesFilesWhenItSelectsGitlinks(t *testing.T) {
	tree := newTestWorktree(t)
	oid := runGit(t, tree.checkout, "rev-parse", "HEAD")
	runGit(t, tree.checkout, "update-index", "--add", "--cacheinfo", "160000,"+oid+",group/sub")
	writeTestFile(t, filepath.Join(tree.checkout, "group", "file"), "keep")
	runGit(t, tree.checkout, "add", "group/file")
	runGit(t, tree.checkout, "commit", "-qm", "Group")
	for _, command := range []string{"git rm -r group", "git mv group renamed"} {
		result, err := fixtureGitTransaction(t, tree, command)
		if err == nil || !strings.Contains(err.Error(), "gitlink") {
			t.Errorf("%s expected gitlink refusal: %+v, %v", command, result, err)
		}
		if data, err := os.ReadFile(filepath.Join(tree.checkout, "group", "file")); err != nil || string(data) != "keep" {
			t.Fatalf("%s changed a file: %q, %v", command, data, err)
		}
	}
}

func TestMoveIntoDirectoryPreservesUnpopulatedGitlink(t *testing.T) {
	tree := newTestWorktree(t)
	writeTestFile(t, filepath.Join(tree.checkout, "group", "keep"), "keep")
	runGit(t, tree.checkout, "add", "group/keep")
	oid := runGit(t, tree.checkout, "rev-parse", "HEAD")
	runGit(t, tree.checkout, "update-index", "--add", "--cacheinfo", "160000,"+oid+",group/a.txt")
	result, err := fixtureGitTransaction(t, tree, "git mv a.txt group")
	if err == nil || !strings.Contains(err.Error(), "gitlink") {
		t.Errorf("expected a refusal for the destination gitlink: %+v, %v", result, err)
	}
	if _, err := os.Stat(filepath.Join(tree.checkout, "a.txt")); err != nil {
		t.Errorf("source was moved: %v", err)
	}
}

func TestDefaultGitRulesProtectMergeRecords(t *testing.T) {
	tree := newTestWorktree(t)
	rules, err := tree.metadata.Rules()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"MERGE_HEAD", "MERGE_MODE", "MERGE_MSG", "AUTO_MERGE", "ORIG_HEAD", "ORIG_HEAD.lock"} {
		for _, line := range strings.Split(rules, "\n") {
			if strings.Contains(line, "(allow file-write*") && strings.Contains(line, filepath.Join(tree.metadata.GitDir, name)+"\"") {
				t.Errorf("%s broadly writable", name)
			}
		}
	}
}
