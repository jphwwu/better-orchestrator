package integration

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

const unchangedFileMarker = "unchanged-file-next-to-the-change"

// startFinishedWriter starts a writer, lets its request end and commits a
// change to shared.txt in its worktree. unchanged.txt is in the checkout too,
// but not in the change.
func startFinishedWriter(h *harness, runtime string) (tree workerCheckout, base string) {
	h.t.Helper()
	commitInitialFile(h)
	if err := os.WriteFile(filepath.Join(h.repo, "unchanged.txt"), []byte(unchangedFileMarker+"\n"), 0600); err != nil {
		h.t.Fatal(err)
	}
	gitInCheckout(h, h.repo, "add", "unchanged.txt")
	gitInCheckout(h, h.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Add a second file")
	base = gitInCheckout(h, h.repo, "rev-parse", "HEAD")

	receipt := cliJSON[testReceipt](h, "start", "--runtime", runtime, "--role", "writing", "--repo", h.repo, "--task", "Wait for the change.")
	if result := cliJSON[core.Request](h, "wait", receipt.RequestID); result.Status != "completed" {
		h.t.Fatalf("writer = %+v", result)
	}

	tree = findWritingCheckout(h.t, cliJSON[listedWorktrees](h, "list"), receipt.WorkerID)
	if err := os.WriteFile(filepath.Join(tree.Path, "shared.txt"), []byte("main\n"+diffBaseMarker+"\n"), 0600); err != nil {
		h.t.Fatal(err)
	}
	gitInCheckout(h, tree.Path, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-am", "Change the shared file")
	return tree, base
}

// expectReviewOfWriterWorktree starts a review worker in the writer's
// worktree and checks that it has the writer's diff.
func expectReviewOfWriterWorktree(h *harness, runtime string, tree workerCheckout, base, reply string) {
	h.t.Helper()
	receipt := cliJSON[testReceipt](h, "start", "--runtime", runtime, "--repo", tree.Path, "--diff-base", base, "--task", "Review the writer's change.")
	if result := cliJSON[core.Request](h, "wait", receipt.RequestID); result.Status != "completed" || result.Reply != reply {
		h.t.Fatalf("review worker = %+v", result)
	}

	status := cliJSON[core.RequestStatus](h, "status", receipt.RequestID)
	if status.DiffBase == nil || status.DiffBase.BaseCommit != base || status.DiffBase.HeadCommit != gitInCheckout(h, tree.Path, "rev-parse", "HEAD") {
		h.t.Fatalf("status diff_base = %+v, want the writer's branch against %s", status.DiffBase, base)
	}
	if patch := readFile(h.t, filepath.Join(status.DiffBase.Snapshot, "committed.patch")); !strings.Contains(patch, "+"+diffBaseMarker) {
		h.t.Fatalf("patch = %q, want the writer's commit", patch)
	}
}

// The service's state directory, which holds the writers' worktrees, is closed
// to Claude Code and OpenCode workers. A review worker started in one of these
// worktrees reads that one, files outside the change included.
func TestInstalledClaudeCodeReviewsInAWritersWorktree(t *testing.T) {
	const final = "Read the file next to the change."
	var results sync.Map
	var calls []readPathCall
	h := newClaudeCodeHarness(t, func(w http.ResponseWriter, r *http.Request, request claudeModelRequest) {
		claudeReadPathModel(calls, final, &results)(w, r, request)
	})
	tree, base := startFinishedWriter(h, "claude-code")
	calls = []readPathCall{{"toolu_unchanged", "Read", map[string]string{"file_path": filepath.Join(tree.Path, "unchanged.txt")}}}

	expectReviewOfWriterWorktree(h, "claude-code", tree, base, final)

	if output := loadResult(&results, "toolu_unchanged"); !strings.HasPrefix(output, "error=false") || !strings.Contains(output, unchangedFileMarker) {
		t.Fatalf("Claude Code's read of an unchanged file returned %q", output)
	}
}

func TestInstalledOpenCodeReviewsInAWritersWorktree(t *testing.T) {
	const final = "Read the file next to the change."
	results := &toolResults{}
	var calls []readPathCall
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		if !request.hasTool("read") {
			return map[string]any{"content": "Title"}
		}
		for _, call := range calls {
			if !request.hasResult(call.id) {
				return openCodeTool(call.id, call.tool, call.input)
			}
			results.record(request, call.id)
		}
		return map[string]any{"content": final}
	})
	h := newSessionFixture(t)
	tree, base := startFinishedWriter(h, "opencode")
	calls = []readPathCall{{"read-unchanged", "read", map[string]string{"path": filepath.Join(tree.Path, "unchanged.txt")}}}

	expectReviewOfWriterWorktree(h, "opencode", tree, base, final)

	if output := results.load("read-unchanged"); !strings.Contains(output, unchangedFileMarker) {
		t.Fatalf("OpenCode's read of an unchanged file returned %q", output)
	}
}
