package integration

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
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
