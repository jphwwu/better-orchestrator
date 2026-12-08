package integration

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

const previewCleanupKey = "\x1b[17~"

func TestUserRemovesReviewedWorktree(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	commitInitialFile(h)
	start := []string{"start", "--repo", h.repo, "--role", "writing", "--task", "Prepare a clean worktree for review.", "--submission-id", "cleanup-start"}
	receipt := cliJSON[testReceipt](h, start...)
	if result := cliJSON[testRequest](h, "wait", receipt.RequestID); result.Status != "completed" {
		t.Fatalf("writing request failed: %+v", result)
	}

	tree := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), receipt.WorkerID)
	session := connectMCP(h)
	checkStatus := func(removed bool) {
		statuses := []core.RequestStatus{
			cliJSON[core.RequestStatus](h, "status", receipt.RequestID),
			mcpJSON[core.RequestStatus](h, session, "request_status", map[string]any{"request_id": receipt.RequestID}),
		}
		for _, status := range statuses {
			if status.Status != "completed" || status.Worktree == nil || workerCheckout(*status.Worktree) != tree || status.WorktreeRemoved != removed {
				t.Errorf("request status with removed=%t: %+v, worktree %+v", removed, status, status.Worktree)
			}
		}
	}
	checkStatus(false)

	terminal := openTerminal(h)
	terminal.expectConversation(h.context, t, h.repo)
	terminal.typeKeys(t, previewCleanupKey)
	terminal.expect(h.context, t, "Review worktree cleanup")
	terminal.expect(h.context, t, tree.Path)
	terminal.expect(h.context, t, tree.Branch)
	terminal.expect(h.context, t, "Uncommitted changes: none")
	terminal.expect(h.context, t, "Unmerged commits: none")
	terminal.expect(h.context, t, "r Remove worktree")
	if _, err := os.Stat(tree.Path); err != nil {
		t.Fatalf("the preview removed the checkout: %v", err)
	}

	terminal.typeKeys(t, "r")
	terminal.expect(h.context, t, "Worktree removed")
	for _, path := range []string{tree.Path, tree.GitDir} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("removed checkout or registration still exists at %s: %v", path, err)
		}
	}

	entries := gitInCheckout(h, h.repo, "worktree", "list", "--porcelain")
	if strings.Contains(entries, tree.Path) || !strings.Contains(entries, "worktree ") {
		t.Errorf("unexpected worktree registration:\n%s", entries)
	}
	gitInCheckout(h, h.repo, "show-ref", "--verify", "refs/heads/"+tree.Branch)
	checkStatus(true)
	terminal.detach(h.context, t)
	h.crash()
	h.startService()
	if got := cliJSON[testReceipt](h, start...); got != receipt {
		t.Errorf("restored receipt = %+v, want %+v", got, receipt)
	}
	checkStatus(true)
	out, err := h.command("submit", "--worker", receipt.WorkerID, "--task", "Resume writing.").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "worker worktree was removed") {
		t.Errorf("restored worker accepted a request for its removed checkout: %v: %s", err, out)
	}

	terminal = openTerminal(h)
	terminal.expectConversation(h.context, t, h.repo)
	terminal.typeKeys(t, previewCleanupKey)
	terminal.expect(h.context, t, "Worktree already removed")
}

func TestCleanupKeepsUncommittedAndUnmergedWorkAfterPreview(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	commitInitialFile(h)
	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Keep the worktree for review.")
	if result := cliJSON[testRequest](h, "wait", receipt.RequestID); result.Status != "completed" {
		t.Fatalf("writing request failed: %+v", result)
	}
	tree := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), receipt.WorkerID)

	terminal := openTerminal(h)
	terminal.expectConversation(h.context, t, h.repo)
	terminal.typeKeys(t, previewCleanupKey)
	terminal.expect(h.context, t, "r Remove worktree")

	untracked := filepath.Join(tree.Path, "local-notes.txt")
	if err := os.WriteFile(untracked, []byte("personal notes"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.repo, ".git", "info", "exclude"), []byte("ignored-notes.txt\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ignored := filepath.Join(tree.Path, "ignored-notes.txt")
	if err := os.WriteFile(ignored, []byte("ignored notes"), 0600); err != nil {
		t.Fatal(err)
	}

	terminal.typeKeys(t, "r")
	terminal.expect(h.context, t, "worktree is no longer eligible")
	for path, want := range map[string]string{untracked: "personal notes", ignored: "ignored notes"} {
		if got := readFile(t, path); got != want {
			t.Errorf("contents at %s = %q, want %q", path, got, want)
		}
	}

	openCleanupAgain(t, h, terminal, "Message this worker")
	terminal.expect(h.context, t, "?? local-notes.txt")
	terminal.expect(h.context, t, "!! ignored-notes.txt")
	for _, path := range []string{untracked, ignored} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	gitInCheckout(h, tree.Path, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "Unmerged checkpoint")
	commit := gitInCheckout(h, tree.Path, "rev-parse", "HEAD")

	offset := openCleanupAgain(t, h, terminal, "Message this worker")
	terminal.expectAfter(h.context, t, offset, "Uncommitted changes: none")
	terminal.expectAfter(h.context, t, offset, commit+" Unmerged checkpoint")
	terminal.expectAfter(h.context, t, offset, "Checkout has unmerged commits")
	terminal.typeKeys(t, "r")
	if got := gitInCheckout(h, tree.Path, "rev-parse", "HEAD"); got != commit {
		t.Fatalf("cleanup changed the unmerged worktree HEAD from %s to %s", commit, got)
	}

	gitInCheckout(h, h.repo, "merge", "--ff-only", tree.Branch)
	offset = openCleanupAgain(t, h, terminal, "Message this worker")
	terminal.expectAfter(h.context, t, offset, "r Remove worktree")
	terminal.typeKeys(t, "r")
	terminal.expectAfter(h.context, t, offset, "Worktree removed")
}

// openCleanupAgain closes the review and opens it again; back is the text the
// view shows again once the review is closed.
func openCleanupAgain(t *testing.T, h *harness, terminal *terminalOutput, back string) int {
	t.Helper()
	offset := len(terminal.contents())
	terminal.typeKeys(t, "\x1b")
	terminal.expectAfter(h.context, t, offset, back)
	offset = len(terminal.contents())
	terminal.typeKeys(t, previewCleanupKey)
	return offset
}

func TestCleanupPreservesMainAndManuallyManagedCheckouts(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	commitInitialFile(h)
	manualPath := filepath.Join(filepath.Dir(h.repo), "manual")
	gitInCheckout(h, h.repo, "worktree", "add", "-b", "manual", manualPath)
	for _, path := range []string{h.repo, manualPath} {
		receipt := cliJSON[testReceipt](h, "start", "--repo", path, "--task", "Inspect an existing checkout.")
		if result := cliJSON[testRequest](h, "wait", receipt.RequestID); result.Status != "completed" {
			t.Fatalf("review request failed: %+v", result)
		}
	}

	terminal := openTerminal(h)
	terminal.expectConversation(h.context, t, h.repo)
	for _, path := range []string{h.repo, manualPath} {
		path, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatal(err)
		}

		offset := len(terminal.contents())
		terminal.typeKeys(t, previewCleanupKey)
		terminal.expectAfter(h.context, t, offset, path)
		terminal.expectAfter(h.context, t, offset, "Checkout is managed outside Better Orchestrator")
		terminal.typeKeys(t, "r")
		if got := readFile(t, filepath.Join(path, "shared.txt")); got != "main" {
			t.Errorf("contents in externally managed checkout %s = %q", path, got)
		}

		offset = len(terminal.contents())
		terminal.typeKeys(t, "\x1b")
		terminal.expectAfter(h.context, t, offset, "Message this worker")
		terminal.typeKeys(t, "\x1b[B")
	}

	if entries := gitInCheckout(h, h.repo, "worktree", "list", "--porcelain"); !strings.Contains(entries, "branch refs/heads/manual") {
		t.Errorf("manually managed worktree registration disappeared:\n%s", entries)
	}
}

func TestCleanupPreservesCheckoutAnotherWorkerUses(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	commitInitialFile(h)
	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Prepare a worktree for review.")
	if result := cliJSON[testRequest](h, "wait", receipt.RequestID); result.Status != "completed" {
		t.Fatalf("writing request failed: %+v", result)
	}
	tree := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), receipt.WorkerID)

	terminal := openTerminal(h)
	terminal.expectConversation(h.context, t, h.repo)
	terminal.typeKeys(t, previewCleanupKey)
	terminal.expect(h.context, t, "r Remove worktree")
	reviewer := cliJSON[testReceipt](h, "start", "--repo", tree.Path, "--task", "Review the writing worker's checkout.")
	if result := cliJSON[testRequest](h, "wait", reviewer.RequestID); result.Status != "completed" {
		t.Fatalf("review request failed: %+v", result)
	}

	reason := "Checkout is used by worker " + reviewer.WorkerID
	terminal.typeKeys(t, "r")
	terminal.expect(h.context, t, "worktree is no longer eligible")
	terminal.expect(h.context, t, reason)
	offset := openCleanupAgain(t, h, terminal, "Message this worker")
	terminal.expectAfter(h.context, t, offset, reason)
	if got := readFile(t, filepath.Join(tree.Path, "shared.txt")); got != "main" {
		t.Errorf("checkout contents = %q", got)
	}
	gitInCheckout(h, tree.Path, "show-ref", "--verify", "refs/heads/"+tree.Branch)
}

func TestCleanupRejectsChangedMergeTargetAndReplacementCheckout(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	commitInitialFile(h)
	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Prepare a worktree for review.")
	if result := cliJSON[testRequest](h, "wait", receipt.RequestID); result.Status != "completed" {
		t.Fatalf("writing request failed: %+v", result)
	}
	tree := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), receipt.WorkerID)

	terminal := openTerminal(h)
	terminal.expectConversation(h.context, t, h.repo)
	terminal.typeKeys(t, previewCleanupKey)
	terminal.expect(h.context, t, "r Remove worktree")

	gitInCheckout(h, h.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "Source branch advances")
	terminal.typeKeys(t, "r")
	terminal.expect(h.context, t, "worktree changed since preview")
	if got := readFile(t, filepath.Join(tree.Path, "shared.txt")); got != "main" {
		t.Errorf("checkout contents = %q", got)
	}

	offset := openCleanupAgain(t, h, terminal, "Message this worker")
	terminal.expectAfter(h.context, t, offset, "r Remove worktree")
	gitInCheckout(h, h.repo, "worktree", "remove", tree.Path)
	gitInCheckout(h, h.repo, "worktree", "add", tree.Path, tree.Branch)
	terminal.typeKeys(t, "r")
	terminal.expect(h.context, t, "Checkout no longer has its orchestrator ownership record")
	if got := readFile(t, filepath.Join(tree.Path, "shared.txt")); got != "main" {
		t.Errorf("independently recreated checkout contents = %q", got)
	}
}

func TestCleanupRechecksActiveWorkAfterPreview(t *testing.T) {
	const followUp = "Keep this worker active."
	started := make(chan struct{})
	release := make(chan struct{})
	model := func(w http.ResponseWriter, r *http.Request) {
		messages, err := modelUserMessages(r)
		if err != nil || len(messages) == 0 {
			http.Error(w, "expected a user message", http.StatusBadRequest)
			return
		}

		if messages[len(messages)-1] == followUp {
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}

		conversationReply(w, "cleanup", reply)
	}

	h := newHarness(t, http.HandlerFunc(model))
	commitInitialFile(h)
	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Prepare a worktree for review.")
	if result := cliJSON[testRequest](h, "wait", receipt.RequestID); result.Status != "completed" {
		t.Fatalf("writing request failed: %+v", result)
	}
	tree := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), receipt.WorkerID)

	terminal := openTerminal(h)
	terminal.expectConversation(h.context, t, h.repo)
	terminal.typeKeys(t, previewCleanupKey)
	terminal.expect(h.context, t, "r Remove worktree")
	active := cliJSON[testReceipt](h, "submit", "--worker", receipt.WorkerID, "--task", followUp)
	select {
	case <-started:
	case <-h.context.Done():
		t.Fatal("follow-up never reached the model")
	}

	terminal.typeKeys(t, "r")
	terminal.expect(h.context, t, "The worker has active or queued work")
	if got := readFile(t, filepath.Join(tree.Path, "shared.txt")); got != "main" {
		t.Errorf("active worktree contents = %q", got)
	}

	close(release)
	if result := cliJSON[testRequest](h, "wait", active.RequestID); result.Status != "completed" {
		t.Errorf("cleanup prevented the follow-up from completing: %+v", result)
	}
}
