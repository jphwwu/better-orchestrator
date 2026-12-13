package codex

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// neverSession is a writing worker started with commit: never. Its Git
// metadata only has to pass validation: the refusal happens before Git runs.
func neverSession(t *testing.T, descriptor worker.Descriptor) *Session {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"w1", "private"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	common := filepath.Join(root, "repo", ".git")
	git := sandbox.GitMetadata{
		CommonDir: common, GitDir: filepath.Join(common, "worktrees", "w1"), Branch: "better-orchestrator/w1",
		NoCommit: descriptor.Commit == worker.CommitNever,
	}
	return &Session{
		context: t.Context(), checkout: filepath.Join(root, "w1"), branch: git.Branch, git: git, private: filepath.Join(root, "private"),
		turn: &turnResult{context: t.Context(), threadID: "thread", turnID: "turn", started: true},
	}
}

func worktreeGitCall(t *testing.T, session *Session, command string) (string, bool) {
	t.Helper()
	params, err := json.Marshal(map[string]any{
		"threadId": "thread", "turnId": "turn", "callId": "call", "tool": worktreeGitToolName,
		"arguments": map[string]string{"command": command},
	})
	if err != nil {
		t.Fatal(err)
	}

	var reply struct {
		ContentItems []struct{ Text string }
		Success      bool
	}
	err = session.handleWorktreeGit(params, func(response any) error {
		data, err := json.Marshal(response)
		if err != nil {
			return err
		}
		return json.Unmarshal(data, &reply)
	})
	if err != nil || len(reply.ContentItems) != 1 {
		t.Fatalf("worktree_git %q: %+v, %v", command, reply, err)
	}
	return reply.ContentItems[0].Text, reply.Success
}

func TestCodexWorktreeGitToolRefusesCommitsOfAWorkerWithCommitNever(t *testing.T) {
	session := neverSession(t, worker.Descriptor{Role: worker.Writing, StartPolicy: worker.StartPolicy{Commit: worker.CommitNever}})

	for _, command := range []string{
		"git commit -m change",
		"git add a.txt && git commit -m change",
		"git commit --amend --no-edit",
	} {
		text, success := worktreeGitCall(t, session, command)
		if success || !strings.Contains(text, "`git commit`") || !strings.Contains(text, "commit: never") {
			t.Errorf("worktree_git %q = %q (success %t); want a refusal naming git commit and the option", command, text, success)
		}
	}

	// Staging is not refused: it reaches the broker, which fails here only
	// because the fixture has no real worktree.
	text, _ := worktreeGitCall(t, session, "git add a.txt")
	if strings.Contains(text, "commit: never") {
		t.Errorf("staging was refused as a commit: %q", text)
	}
}

func TestCodexWorktreeGitToolStillCommitsWhenCommitIsAuto(t *testing.T) {
	session := neverSession(t, worker.Descriptor{Role: worker.Writing})
	text, _ := worktreeGitCall(t, session, "git commit -m change")
	if strings.Contains(text, "commit: never") {
		t.Errorf("a worker with commit: auto was refused: %q", text)
	}
}

// Codex's shell wraps every command in zsh -lc, and a worker can spell a
// commit without a literal git commit. None of these may run outside the
// sandbox or reach the user: the shared Git directory is writable there.
func TestCodexEscalationsThatMentionGitAreDeclinedWithoutAskingForAWorkerWithCommitNever(t *testing.T) {
	session := neverSession(t, worker.Descriptor{Role: worker.Writing, StartPolicy: worker.StartPolicy{Commit: worker.CommitNever, AskApprovals: true}})
	observer := &ApprovalObserver{Writable: true, ApprovalObserver: runtime.ApprovalObserver{
		Pending: func(string, runtime.Operation, func(runtime.Decision) error) {
			t.Error("the user was asked about an escalation that mentions git")
		},
	}}

	for _, command := range []string{
		`git -c alias.ci=commit ci -m change`,
		`env -i git commit -m change`,
		`/usr/bin/git commit -m change`,
		`/bin/zsh -lc "sh -c 'git commit -m change'"`,
		`/bin/zsh -lc "bash -c \"git -c alias.ci=commit ci\""`,
		`git commit-tree HEAD^{tree} -m x && git update-ref refs/heads/better-orchestrator/w1 HEAD`,
		`/bin/zsh -lc 'tree=$(git write-tree) && git update-ref refs/heads/better-orchestrator/w1 $(git commit-tree $tree -p HEAD -m x)'`,
		`git-commit -m change`,
		`git push origin HEAD`,
	} {
		steer, handled := session.answerInsideWorktree(observer, runtime.Operation{Kind: "command", Command: command, Cwd: session.checkout})
		if !handled || !strings.Contains(steer, "commit: never") {
			t.Errorf("escalated %q: handled %t, steer %q", command, handled, steer)
		}
	}
}

// Declining is for git only: other escalations still ask, with commit: never
// as with commit: auto, and a worker that commits keeps its escalations.
func TestCodexEscalationsWithoutGitStillAskForAWorkerWithCommitNever(t *testing.T) {
	never := neverSession(t, worker.Descriptor{Role: worker.Writing, StartPolicy: worker.StartPolicy{Commit: worker.CommitNever, AskApprovals: true}})
	auto := neverSession(t, worker.Descriptor{Role: worker.Writing, StartPolicy: worker.StartPolicy{AskApprovals: true}})
	observer := &ApprovalObserver{Writable: true}

	for _, command := range []string{"curl https://example.com", "/bin/zsh -lc 'npm test'", "xcrun simctl list", "digit install"} {
		if steer, handled := never.answerInsideWorktree(observer, runtime.Operation{Kind: "command", Command: command, Cwd: never.checkout}); handled {
			t.Errorf("escalated %q without git was handled: %q", command, steer)
		}
	}
	for _, command := range []string{`git -c alias.ci=commit ci -m change`, `/bin/zsh -lc "sh -c 'git push'"`} {
		if steer, handled := auto.answerInsideWorktree(observer, runtime.Operation{Kind: "command", Command: command, Cwd: auto.checkout}); handled {
			t.Errorf("escalated %q of a worker with commit: auto was handled: %q", command, steer)
		}
	}
}

// With approvals enabled, an escalated git commit is declined with the
// refusal instead of asking the user, and nothing runs outside the sandbox.
func TestCodexEscalatedCommitIsRefusedWithoutAskingForAWorkerWithCommitNever(t *testing.T) {
	session := neverSession(t, worker.Descriptor{Role: worker.Writing, StartPolicy: worker.StartPolicy{Commit: worker.CommitNever, AskApprovals: true}})
	observer := &ApprovalObserver{Writable: true, ApprovalObserver: runtime.ApprovalObserver{
		Pending: func(string, runtime.Operation, func(runtime.Decision) error) {
			t.Error("the user was asked about a refused commit")
		},
	}}
	checkout := session.checkout

	for _, command := range []string{"git commit -m change", "git add -A && git commit -m change"} {
		steer, handled := session.answerInsideWorktree(observer, runtime.Operation{Kind: "command", Command: command, Cwd: checkout})
		if !handled || !strings.Contains(steer, "`git commit`") || !strings.Contains(steer, "commit: never") {
			t.Errorf("escalated %q: handled %t, steer %q", command, handled, steer)
		}
	}
}

func TestCodexDeclinesEscalatedWritesOutsideBrokerPolicy(t *testing.T) {
	session := neverSession(t, worker.Descriptor{Role: worker.Writing, StartPolicy: worker.StartPolicy{AskApprovals: true}})
	session.git.MergeBase = "refs/heads/main"
	observer := &ApprovalObserver{Writable: true}
	for _, command := range []string{"git checkout --theirs a.txt", "git push origin HEAD", "git merge other", "git rebase main", "git cherry-pick main", "git -C .. mv a b"} {
		report, handled := session.answerInsideWorktree(observer, runtime.Operation{Kind: "command", Command: command, Cwd: session.checkout})
		if !handled || !strings.Contains(report, "git commit -F <file in $TMPDIR>") {
			t.Errorf("%s: handled %t, %q", command, handled, report)
		}
	}
}
