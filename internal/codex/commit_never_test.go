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
	session := neverSession(t, worker.Descriptor{Role: worker.Writing, Commit: worker.CommitNever})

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

// With approvals enabled, an escalated git commit is declined with the
// refusal instead of asking the user, and nothing runs outside the sandbox.
func TestCodexEscalatedCommitIsRefusedWithoutAskingForAWorkerWithCommitNever(t *testing.T) {
	session := neverSession(t, worker.Descriptor{Role: worker.Writing, Commit: worker.CommitNever, AskApprovals: true})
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
