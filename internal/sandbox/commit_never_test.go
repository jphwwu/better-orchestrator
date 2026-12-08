package sandbox

import (
	"errors"
	"strings"
	"testing"
)

// A worker started with commit: never keeps staging; every command that
// commits is refused with a message naming the subcommand and the option.
func TestRunGitRefusesCommitsOfAWorkerWithCommitNever(t *testing.T) {
	tree := newTestWorktree(t)
	tree.metadata.NoCommit = true
	head := runGit(t, tree.repository, "rev-parse", "better-orchestrator/w1")
	writeTestFile(t, tree.checkout+"/a.txt", "worker\n")

	for _, command := range []string{
		"git commit -m change",
		"git commit -am change",
		"git add a.txt && git commit -m change",
		"git add -A; git commit -qm change",
		"git commit --amend --no-edit",
		"git commit -m change -- a.txt",
		"git -C . commit -m change",
		"git --no-pager commit -m change",
	} {
		result, err := RunGit(t.Context(), command, tree.checkout, tree.metadata)
		var refused *CommitRefusedError
		if !errors.As(err, &refused) {
			t.Errorf("RunGit(%q) = %+v, %v; want a refusal of git commit", command, result, err)
			continue
		}
		for _, want := range []string{"git commit", "commit: never"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("refusal of %q = %q, want it to name %q", command, err, want)
			}
		}
	}

	if got := runGit(t, tree.repository, "rev-parse", "better-orchestrator/w1"); got != head {
		t.Errorf("the branch moved from %s to %s", head, got)
	}
	if staged := runGit(t, tree.checkout, "diff", "--cached", "--name-only"); staged != "" {
		t.Errorf("a refused chain staged %q; nothing in it may run", staged)
	}
}

func TestRunGitStillStagesForAWorkerWithCommitNever(t *testing.T) {
	tree := newTestWorktree(t)
	tree.metadata.NoCommit = true
	head := runGit(t, tree.repository, "rev-parse", "better-orchestrator/w1")
	writeTestFile(t, tree.checkout+"/a.txt", "worker\n")

	result, err := RunGit(t.Context(), "git add a.txt", tree.checkout, tree.metadata)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("staging was refused: %+v, %v", result, err)
	}
	if staged := runGit(t, tree.checkout, "diff", "--cached", "--name-only"); staged != "a.txt" {
		t.Errorf("staged = %q, want a.txt", staged)
	}
	if got := runGit(t, tree.repository, "rev-parse", "better-orchestrator/w1"); got != head {
		t.Errorf("staging moved the branch from %s to %s", head, got)
	}
}

// Without the option the broker commits as before.
func TestRunGitCommitsWhenCommitIsAuto(t *testing.T) {
	tree := newTestWorktree(t)
	writeTestFile(t, tree.checkout+"/a.txt", "worker\n")

	result, err := RunGit(t.Context(), "git add a.txt && git commit -qm auto", tree.checkout, tree.metadata)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("commit failed: %+v, %v", result, err)
	}
	if got := runGit(t, tree.repository, "log", "-1", "--format=%s", "better-orchestrator/w1"); got != "auto" {
		t.Errorf("branch head = %q", got)
	}
}

// The broker refuses what it cannot run by naming the subcommand, so a worker
// whose chain was refused knows which step to fix. A chain is validated as a
// whole before any step runs.
func TestRunGitNamesTheRefusedSubcommand(t *testing.T) {
	tree := newTestWorktree(t)
	writeTestFile(t, tree.checkout+"/a.txt", "worker\n")

	for command, want := range map[string]string{
		"git add a.txt && git commit -F /etc/passwd":  "`git commit`",
		"git add a.txt && git push origin HEAD":       "`git push`",
		"git add a.txt && touch unexpected.txt":       "`touch`",
		"git add ../outside.txt && git commit -m two": "`git add`",
	} {
		_, err := RunGit(t.Context(), command, tree.checkout, tree.metadata)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("RunGit(%q) error = %v, want it to name %s", command, err, want)
		}
	}
	if staged := runGit(t, tree.checkout, "diff", "--cached", "--name-only"); staged != "" {
		t.Errorf("a refused chain staged %q", staged)
	}
}

func TestClassifyRefusesCommitsWhenCommitIsNever(t *testing.T) {
	scope, checkout := testScope(t)
	scope.NoCommit = true

	for _, command := range []string{
		"git commit -m change",
		"git add -A && git commit -m change",
		"git commit --amend --no-edit",
		`git commit -m "$(cat message)"`,
		"git -C . commit -m change",
	} {
		if got := Classify(command, checkout, scope); got != RefuseCommit {
			t.Errorf("Classify(%q) = %v, want RefuseCommit", command, got)
		}
		if got := ClassifyRuntimeShell(command, checkout, &scope, true); got != RefuseCommit {
			t.Errorf("ClassifyRuntimeShell(%q) = %v, want RefuseCommit", command, got)
		}
	}

	for command, want := range map[string]Verdict{
		"git add a.txt":     Commit,
		"git add -A":        Commit,
		"git status":        Read,
		"git diff --cached": Read,
	} {
		if got := Classify(command, checkout, scope); got != want {
			t.Errorf("Classify(%q) = %v, want %v with commit: never", command, got, want)
		}
	}
}

func TestClassifyStillCommitsWhenCommitIsAuto(t *testing.T) {
	scope, checkout := testScope(t)
	if got := Classify("git add -A && git commit -m change", checkout, scope); got != Commit {
		t.Errorf("Classify = %v, want Commit", got)
	}
}

// Only git add and git commit reach the shared Git data through the broker;
// every other command that creates a commit finds no way in: the classifier
// never routes it to the broker and the broker never runs it.
func TestNoOtherGitSubcommandCommitsThroughTheBroker(t *testing.T) {
	scope, checkout := testScope(t)
	for _, command := range []string{
		"git commit-tree HEAD^{tree} -m x",
		"git merge other",
		"git merge --ff-only other",
		"git cherry-pick HEAD~1",
		"git revert HEAD",
		"git am patch.mbox",
		"git stash",
		"git stash push -m x",
		"git rebase main",
		"git pull",
		"git tag v1",
		"git notes add -m x",
		"git update-ref refs/heads/x HEAD",
		"git write-tree",
		"git hash-object -w a.txt",
	} {
		if got := Classify(command, checkout, scope); got == Commit || got == Read {
			t.Errorf("Classify(%q) = %v; the broker must not run it", command, got)
		}
		segments, ok := parseShell(command)
		if !ok {
			continue
		}
		if _, ok := brokerSteps(segments, checkout); ok {
			t.Errorf("brokerSteps accepted %q", command)
		}
	}
}

func TestMentionsGitFindsEveryTokenThatNamesGit(t *testing.T) {
	for command, want := range map[string]bool{
		"git commit -m x":                                   true,
		"git -c alias.ci=commit ci":                         true,
		"env -i git commit -m x":                            true,
		"/usr/bin/git commit -m x":                          true,
		`/bin/zsh -lc "sh -c 'git commit -m x'"`:            true,
		`zsh -lc 'echo ok; (git write-tree)'`:               true,
		"git commit-tree HEAD^{tree} && git update-ref a b": true,
		"GIT_DIR=/x make":                                   false,
		"git-commit -m x":                                   true,
		"curl https://github.com/x":                         false,
		"npm test":                                          false,
		"digit install":                                     false,
		"cat .gitignore":                                    false,
	} {
		if got := MentionsGit(command); got != want {
			t.Errorf("MentionsGit(%q) = %t, want %t", command, got, want)
		}
	}
}

func TestCommitRefusalNamesTheSubcommandAndTheOption(t *testing.T) {
	message := CommitRefusal()
	for _, want := range []string{"`git commit`", "commit: never", "--commit", "git add"} {
		if !strings.Contains(message, want) {
			t.Errorf("CommitRefusal = %q, want %q", message, want)
		}
	}
}

func TestDeclinedGitNamesTheSubcommand(t *testing.T) {
	for command, want := range map[string]string{
		"git commit -m change -- file":      "`git commit`",
		"git -C ../other add file":          "`git add`",
		"git add file && go test ./...":     "`git add`",
		"git switch other && git commit -m": "`git commit`",
	} {
		message := DeclinedGit(command)
		if !strings.Contains(message, want) || !strings.Contains(message, CommitGuidance) {
			t.Errorf("DeclinedGit(%q) = %q, want %s and the guidance", command, message, want)
		}
	}
	if got := DeclinedGit("echo hello"); got != CommitGuidance {
		t.Errorf("DeclinedGit without a Git write = %q, want the plain guidance", got)
	}
}

func TestGitBrokerReportKeepsTheRefusalOfACommit(t *testing.T) {
	report, code := GitBrokerReport("git commit -m change", GitRun{}, &CommitRefusedError{})
	if code != 1 || !strings.Contains(report, "`git commit`") || !strings.Contains(report, "commit: never") {
		t.Errorf("report = %q, %d", report, code)
	}
	if strings.Contains(report, "stopped without a final Git exit code") {
		t.Errorf("a refusal is not a broker failure: %q", report)
	}

	report = gitRunReport("git commit -m change", GitRun{}, &CommitRefusedError{})
	if !strings.Contains(report, "`git commit`") || !strings.Contains(report, "commit: never") {
		t.Errorf("run report = %q", report)
	}
}
