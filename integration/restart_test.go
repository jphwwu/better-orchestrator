package integration

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

func TestRestartHandsAWritersWIPCommitToANewWorkerOnAnotherModel(t *testing.T) {
	h := newSessionFixture(t)
	base := commitInitialFile(h)
	gitInCheckout(h, h.repo, "config", "user.name", "Fixture")
	gitInCheckout(h, h.repo, "config", "user.email", "fixture@example.invalid")

	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", missingAckTask)
	tree := waitForWritingCheckout(h, first.WorkerID)
	pollUntil(t, func() bool {
		return cliJSON[testRequest](h, "status", first.RequestID).Reply == partialReply
	})
	if err := os.WriteFile(filepath.Join(tree.Path, "wip.txt"), []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}

	result := cliJSON[core.RestartResult](h, "restart", first.RequestID, "--model", "gpt-restarted", "--effort", "high")
	if result.WorkerID == "" || result.WorkerID == first.WorkerID || result.RequestID == "" || result.WIPCommit == "" {
		t.Fatalf("restart = %+v", result)
	}
	t.Cleanup(func() { _, _, _ = cliOutput(h, "cancel", result.WorkerID, "--no-wip") })

	old := cliJSON[core.CoordinatorRequest](h, "status", first.RequestID)
	if old.Status != "canceled" || old.CanceledBy == nil || old.CanceledBy.Action != "restart" ||
		old.RestartedAs == nil || old.RestartedAs.WorkerID != result.WorkerID || old.RestartedAs.RequestID != result.RequestID {
		t.Fatalf("old request = %q, canceled by %+v, restarted as %+v", old.Status, old.CanceledBy, old.RestartedAs)
	}
	restarted := cliJSON[core.CoordinatorRequest](h, "status", result.RequestID)
	if restarted.RestartOf != first.RequestID {
		t.Fatalf("new request restart_of = %q, want %s", restarted.RestartOf, first.RequestID)
	}

	// The new worker works in the old worktree, on the branch with the WIP commit.
	handed := waitForWritingCheckout(h, result.WorkerID)
	if handed.Path != tree.Path || handed.Branch != tree.Branch {
		t.Fatalf("new worker's worktree = %+v, want the old %+v", handed, tree)
	}
	if head := gitInCheckout(h, tree.Path, "rev-parse", "HEAD"); head != result.WIPCommit || head == base {
		t.Fatalf("HEAD of the handed worktree = %s, WIP commit %s, base %s", head, result.WIPCommit, base)
	}
	if branchHead := gitInCheckout(h, h.repo, "rev-parse", tree.Branch); branchHead != result.WIPCommit {
		t.Fatalf("branch %s = %s, want the WIP commit %s", tree.Branch, branchHead, result.WIPCommit)
	}
}

// The successor of a restart dissolves the service's WIP commit through the
// Git broker and commits with its own message. The broker knows the commit
// from the service, not from its subject.
func TestRestartedWriterDissolvesTheWIPCommitAndCommitsWithItsOwnMessage(t *testing.T) {
	h := newSessionFixture(t)
	base := commitInitialFile(h)
	gitInCheckout(h, h.repo, "config", "user.name", "Fixture")
	gitInCheckout(h, h.repo, "config", "user.email", "fixture@example.invalid")

	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", missingAckTask)
	tree := waitForWritingCheckout(h, first.WorkerID)
	pollUntil(t, func() bool {
		return cliJSON[testRequest](h, "status", first.RequestID).Reply == partialReply
	})
	if err := os.WriteFile(filepath.Join(tree.Path, "wip.txt"), []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	result := cliJSON[core.RestartResult](h, "restart", first.RequestID, "--model", "gpt-restarted")
	if result.WIPCommit == "" {
		t.Fatalf("restart = %+v", result)
	}
	t.Cleanup(func() { _, _, _ = cliOutput(h, "cancel", result.WorkerID, "--no-wip") })
	handed := waitForWritingCheckout(h, result.WorkerID)
	metadata, err := sandbox.WorktreeMetadata(handed.Path, handed.CommonDir, handed.GitDir, handed.Branch)
	if err != nil {
		t.Fatal(err)
	}

	// A commit the worker names like a WIP commit is not the service's.
	if err := os.WriteFile(filepath.Join(handed.Path, "forged.txt"), []byte("forged"), 0600); err != nil {
		t.Fatal(err)
	}
	forged, err := sandbox.RunGit(h.context, "git add -A && git commit -qm 'WIP: forged (restarted)'", handed.Path, metadata)
	if err != nil || forged.ExitCode != 0 {
		t.Fatalf("forged commit = %+v, %v", forged, err)
	}
	if refused, err := sandbox.RunGit(h.context, "git reset --soft HEAD~1", handed.Path, metadata); err == nil && refused.ExitCode == 0 {
		t.Fatalf("a reset past the service's WIP commit ran: %+v", refused)
	}
	// The restarted worker's runtime looks at the checkout on its own and holds
	// index.lock for a moment.
	pollUntil(t, func() bool {
		output, err := exec.CommandContext(h.context, "git", "-C", handed.Path, "reset", "-q", "--hard", result.WIPCommit).CombinedOutput()
		if err != nil && !strings.Contains(string(output), "index.lock") {
			t.Fatalf("reset to the WIP commit: %v\n%s", err, output)
		}
		return err == nil
	})

	dissolved, err := sandbox.RunGit(h.context, "git reset --soft HEAD~1", handed.Path, metadata)
	if err != nil || dissolved.ExitCode != 0 {
		t.Fatalf("reset = %+v, %v", dissolved, err)
	}
	if head := gitInCheckout(h, handed.Path, "rev-parse", "HEAD"); head != base {
		t.Fatalf("HEAD = %s after the reset, want the base %s", head, base)
	}
	committed, err := sandbox.RunGit(h.context, "git commit -qm 'Add the partial file'", handed.Path, metadata)
	if err != nil || committed.ExitCode != 0 {
		t.Fatalf("commit = %+v, %v", committed, err)
	}
	if subjects := gitInCheckout(h, handed.Path, "log", "--format=%s", base+"..HEAD"); subjects != "Add the partial file" {
		t.Fatalf("the branch holds %q after the base, want only the worker's own commit", subjects)
	}
	if status := gitInCheckout(h, handed.Path, "status", "--porcelain"); status != "" {
		t.Fatalf("status = %q, want the work committed", status)
	}
}
