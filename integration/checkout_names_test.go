package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestWriterPreservesUnreportedCaseRename(t *testing.T) {
	h := inCodexThread(newSessionFixture(t), deliveryOwnerSession)
	writeTestFile(t, filepath.Join(h.repo, "invoice"), "19")
	gitInCheckout(h, h.repo, "add", "invoice")
	commitInitialFile(h)
	if _, err := os.Lstat(filepath.Join(h.repo, "Invoice")); os.IsNotExist(err) {
		t.Skip("case-sensitive filesystem")
	}
	writer := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", pendingQuestionTask, "--check", "ls -1 | grep -Fx Invoice")
	question := cliJSON[core.CoordinatorRequest](h, "wait", writer.RequestID)
	if !question.AwaitingAnswer {
		t.Fatal("expected writer to wait for input")
	}
	tree := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), writer.WorkerID)
	if err := os.Rename(filepath.Join(tree.Path, "invoice"), filepath.Join(tree.Path, "Invoice")); err != nil {
		t.Fatal(err)
	}
	if got := gitInCheckout(h, tree.Path, "status", "--porcelain"); got != "" {
		t.Fatalf("Git saw the rename: %q", got)
	}
	cliJSON[struct{}](h, "answer", writer.RequestID, "--text", "Markdown")
	result := cliJSON[core.CoordinatorRequest](h, "wait", writer.RequestID, "--ack", question.AckID)
	if result.Status != "completed" || result.Check == nil || result.Check.Status != "passed" {
		t.Fatalf("local check: %+v", result.Check)
	}
	if result.Uncommitted != nil || result.WorktreeOutcome != "unknown" {
		t.Errorf("unexpected clean outcome: %+v", result.RequestWorktreeOutcome)
	}
	fresh := filepath.Join(t.TempDir(), "fresh")
	gitInCheckout(h, tree.Path, "worktree", "add", "--detach", fresh, "HEAD")
	requireName := func(dir, want string) {
		t.Helper()
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if entry.Name() == want {
				return
			}
		}
		t.Fatalf("missing exact name %q in %v", want, entries)
	}
	requireName(fresh, "invoice")
	requireName(tree.Path, "Invoice")

	loseTargetedDelivery(t, h, "changes", writer.RequestID)
	late, err := h.command("changes", writer.RequestID, "--patch").Output()
	if err != nil {
		t.Fatal(err)
	}
	second := mcpJSON[core.RequestChanges](h, connectMCP(h), "request_changes", map[string]any{"request_id": writer.RequestID})
	var first core.RequestChanges
	if err := json.Unmarshal(late, &first); err != nil {
		t.Fatal(err)
	}
	for _, c := range []core.RequestChanges{first, second} {
		if c.Worktree.Staged.Patch+c.Worktree.Unstaged.Patch != "" || c.Transfer.Match != "unverified" || c.Acceptance.Ready ||
			!strings.Contains(strings.Join(c.Acceptance.Blockers, " "), "spelling") || !strings.Contains(c.Acceptance.NextAction, "Keep") {
			t.Errorf("unexpected assessment: %+v, %+v", c.Transfer, c.Acceptance)
		}
	}
	loseTargetedDelivery(t, h, "close", writer.WorkerID)
	for range 2 {
		closed := cliJSON[closeWorktreeReceipt](h, "close", writer.WorkerID)
		if closed.WorktreeRemoved || closed.BranchRemoved || !strings.Contains(closed.WorktreeKept, "spelling") || !strings.Contains(closed.WorktreeKept, "Save") {
			t.Fatalf("close: %+v", closed)
		}
		requireName(tree.Path, "Invoice")
		gitInCheckout(h, h.repo, "show-ref", "--verify", "refs/heads/"+tree.Branch)
	}
}
