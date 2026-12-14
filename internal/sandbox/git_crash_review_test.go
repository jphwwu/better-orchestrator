package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/processgroup"
)

func TestBrokerMergeCrashRecovery(t *testing.T) {
	for _, scenario := range []struct {
		name, command, cut string
		conflict           bool
	}{
		{"merge committed with metadata left", "git merge main", "merge commit", false},
		{"merge resolution committed with metadata left", "git commit --no-edit", "merge commit", true},
		{"merge strategy finished", "git merge main", "strategy", false},
		{"conflict index published", "git merge main", "publication", true},
		{"abort finished", "git merge --abort", "abort", true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			tree := newTestWorktree(t)
			tree.metadata.MergeBase = "refs/heads/main"
			writeTestFile(t, filepath.Join(tree.repository, "base.txt"), "added by base\n")
			if scenario.conflict {
				writeTestFile(t, filepath.Join(tree.repository, "a.txt"), "base side\n")
				writeTestFile(t, filepath.Join(tree.checkout, "a.txt"), "worker side\n")
				runGit(t, tree.checkout, "commit", "-qam", "Worker side")
			}
			runGit(t, tree.repository, "add", "-A")
			runGit(t, tree.repository, "commit", "-qm", "Base side")
			ours := runGit(t, tree.checkout, "rev-parse", "HEAD")
			theirs := runGit(t, tree.repository, "rev-parse", "HEAD")
			if scenario.cut == "abort" || scenario.command == "git commit --no-edit" {
				run, err := fixtureGitTransaction(t, tree, "git merge main")
				if err != nil || run.ExitCode != 1 {
					t.Fatalf("start the conflicted merge: %+v, %v", run, err)
				}
			}
			if scenario.command == "git commit --no-edit" {
				writeTestFile(t, filepath.Join(tree.checkout, "a.txt"), "resolved\n")
				runGit(t, tree.checkout, "add", "a.txt")
			}
			gitPath := crashReviewGit(t, tree, scenario.command, scenario.cut)
			if err := settleCrashedBroker(t.Context(), tree, gitPath); err != nil {
				t.Fatalf("settle the crash: %v", err)
			}
			headFile := filepath.Join(tree.metadata.GitDir, "MERGE_HEAD")
			switch scenario.cut {
			case "strategy", "publication":
				if got, err := os.ReadFile(headFile); err != nil || strings.TrimSpace(string(got)) != theirs {
					t.Errorf("pending merge = %q, %v, want %s", got, err, theirs)
				}
				run, err := fixtureGitTransaction(t, tree, "git merge --abort")
				if err != nil || run.ExitCode != 0 {
					t.Errorf("abort the recovered merge: %+v, %v", run, err)
				}
			case "merge commit":
				if got := runGit(t, tree.checkout, "log", "-1", "--format=%P"); got != ours+" "+theirs {
					t.Errorf("merge head parents = %q, want %s %s", got, ours, theirs)
				}
				for _, name := range []string{"MERGE_HEAD", "MERGE_MODE", "MERGE_MSG", mergeParentsFile, mergeRecoveryFile} {
					if _, err := os.Stat(filepath.Join(tree.metadata.GitDir, name)); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("%s remains: %v", name, err)
					}
				}
			}
			if got := runGit(t, tree.checkout, "status", "--porcelain"); got != "" {
				t.Errorf("status after recovery = %q, want clean", got)
			}
		})
	}
}

func TestBrokerInterruptedCommitKeepsIntentToAdd(t *testing.T) {
	tree := newTestWorktree(t)
	writeTestFile(t, filepath.Join(tree.checkout, "a.txt"), "changed\n")
	writeTestFile(t, filepath.Join(tree.checkout, "later.txt"), "later\n")
	runGit(t, tree.checkout, "add", "a.txt")
	runGit(t, tree.checkout, "add", "-N", "later.txt")
	gitPath := crashReviewGit(t, tree, "git commit -m saved", "commit")
	if err := settleCrashedBroker(t.Context(), tree, gitPath); err != nil {
		t.Fatal(err)
	}
	if got := runGit(t, tree.checkout, "diff", "--cached", "--name-only"); got != "" {
		t.Errorf("staged files = %q, want none", got)
	}
	if got := runGit(t, tree.checkout, "ls-files", "later.txt"); got != "later.txt" {
		t.Errorf("intent-to-add entry = %q", got)
	}
}

func TestBrokerStoppedCommitKeepsIntentToAdd(t *testing.T) {
	tree := newTestWorktree(t)
	writeTestFile(t, filepath.Join(tree.checkout, "a.txt"), "changed\n")
	writeTestFile(t, filepath.Join(tree.checkout, "later.txt"), "later\n")
	runGit(t, tree.checkout, "add", "a.txt")
	runGit(t, tree.checkout, "add", "-N", "later.txt")
	run, err := killedGit(t, tree, "git commit -m saved", `xcrun_nocache=1 git "$@"`)
	if err != nil || !strings.Contains(run.Output, "it had made the commit") {
		t.Fatalf("stopped commit: %+v, %v", run, err)
	}
	if got := runGit(t, tree.checkout, "diff", "--cached", "--name-only"); got != "" {
		t.Errorf("staged files = %q, want none", got)
	}
	if got := runGit(t, tree.checkout, "ls-files", "later.txt"); got != "later.txt" {
		t.Errorf("intent-to-add entry = %q", got)
	}
}

func TestBrokerHoldExplainsHowToRecover(t *testing.T) {
	for _, scenario := range []string{"damaged record", "missing checkout", "wrong branch"} {
		t.Run(scenario, func(t *testing.T) {
			tree := newTestWorktree(t)
			writeTestFile(t, filepath.Join(tree.checkout, "a.txt"), "changed\n")
			runGit(t, tree.checkout, "add", "a.txt")
			gitPath := crashReviewGit(t, tree, "git commit -m saved", "commit")
			record := filepath.Join(tree.metadata.GitDir, brokerStateDir, brokerJournal)
			var err error
			var want []string
			var repair func()
			switch scenario {
			case "damaged record":
				writeTestFile(t, record, "")
				err = settleCrashedBroker(t.Context(), tree, gitPath)
				want = []string{record, "if no Git runs in this worktree, remove this file"}
				repair = func() {
					if err := os.Remove(record); err != nil {
						t.Fatal(err)
					}
				}
			case "missing checkout":
				if err := os.Rename(tree.checkout, tree.checkout+"-moved"); err != nil {
					t.Fatal(err)
				}
				err = SettleGitBroker(t.Context(), tree.checkout, tree.metadata)
				want = []string{tree.checkout, "restore the checkout"}
				repair = func() {
					if err := os.Rename(tree.checkout+"-moved", tree.checkout); err != nil {
						t.Fatal(err)
					}
				}
			case "wrong branch":
				outer := filepath.Join(tree.metadata.GitDir, "index.lock")
				if err := os.Remove(outer); err != nil {
					t.Fatal(err)
				}
				runGit(t, tree.checkout, "checkout", "-q", "-b", "other")
				err = settleCrashedBroker(t.Context(), tree, gitPath)
				want = []string{fmt.Sprintf("git -C %q switch %s", tree.checkout, tree.metadata.Branch)}
				repair = func() { runGit(t, tree.checkout, "switch", tree.metadata.Branch) }
			}
			for _, part := range want {
				if err == nil || !strings.Contains(err.Error(), part) {
					t.Errorf("hold = %v, want %q", err, part)
				}
			}
			repair()
			if err := settleCrashedBroker(t.Context(), tree, gitPath); err != nil {
				t.Errorf("settlement after following the remedy: %v", err)
			}
		})
	}
}

func TestBrokerSettlesAProcessGroupFromAnEarlierBoot(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, brokerStateDir)
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	group := exec.Command("/bin/sh", "-c", "/bin/sleep 30 &")
	group.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := group.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = processgroup.Kill(group.Process.Pid) }()
	if err := group.Wait(); err != nil {
		t.Fatal(err)
	}
	if start, err := processgroup.LeaderStart(group.Process.Pid); err != nil || start != 0 || processgroup.Gone(group.Process.Pid) {
		t.Fatalf("want a running group without its leader, leader start %d, error %v", start, err)
	}
	record := filepath.Join(state, brokerJournal)
	writeTestFile(t, record, fmt.Sprintf(`{"Group":%d,"Started":1,"Boot":"1"}`, group.Process.Pid))
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := settleGitBroker(ctx, dir, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(record); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("record after settlement = %v", err)
	}
}

func crashReviewGit(t *testing.T, tree testWorktree, command, cut string) string {
	t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	service := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestBrokerReviewCrashService$")
	service.Env = append(os.Environ(), "BROKER_REVIEW_CHECKOUT="+tree.checkout,
		"BROKER_REVIEW_COMMON="+tree.metadata.CommonDir, "BROKER_REVIEW_PRIVATE="+tree.private,
		"BROKER_REVIEW_GIT="+gitPath, "BROKER_REVIEW_COMMAND="+command, "BROKER_REVIEW_CUT="+cut)
	out, err := service.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("the service exited without the intended kill: %v\n%s", err, out)
	}
	return gitPath
}

func TestBrokerReviewCrashService(t *testing.T) {
	checkout := os.Getenv("BROKER_REVIEW_CHECKOUT")
	if checkout == "" {
		return
	}
	common, private := os.Getenv("BROKER_REVIEW_COMMON"), os.Getenv("BROKER_REVIEW_PRIVATE")
	gitPath, cut := os.Getenv("BROKER_REVIEW_GIT"), os.Getenv("BROKER_REVIEW_CUT")
	tree := testWorktree{checkout: checkout, private: private, metadata: GitMetadata{
		CommonDir: common, GitDir: filepath.Join(common, "worktrees", "w1"), Branch: "better-orchestrator/w1",
		GitWritePolicy: GitWritePolicy{MergeBase: "refs/heads/main"},
	}}
	run, err := fixtureGitCommand(t, tree, os.Getenv("BROKER_REVIEW_COMMAND"), func(_ string, args []string) *exec.Cmd {
		target := cut == "merge commit" && args[0] == "commit" ||
			cut == "commit" && args[0] == "commit" ||
			cut == "strategy" && args[0] == "merge-recursive" ||
			cut == "publication" && args[0] == "ls-files" && args[1] == "--unmerged" ||
			cut == "abort" && args[0] == "merge" && args[1] == "--abort"
		if !target {
			return exec.CommandContext(t.Context(), gitPath, args...)
		}
		// Stop the service after Git changed the selected state, but before
		// the service can publish any more metadata or the final index.
		const script = `
case "$1" in
  "merge commit")
    for name in MERGE_HEAD MERGE_MODE MERGE_MSG; do
      cp "$GIT_DIR/$name" "$2/$name" || exit
    done
    "$4" "${@:5}" || exit
    for name in MERGE_HEAD MERGE_MODE MERGE_MSG; do
      cp "$2/$name" "$GIT_DIR/$name" || exit
    done ;;
  publication) ;;
  *) "$4" "${@:5}" || exit ;;
esac
kill -KILL "$3"
`
		return exec.CommandContext(t.Context(), "/bin/bash", append([]string{"-c", script, "crash-git",
			cut, private, fmt.Sprint(os.Getpid()), gitPath}, args...)...)
	})
	t.Fatalf("test service was not killed: %+v, %v", run, err)
}
