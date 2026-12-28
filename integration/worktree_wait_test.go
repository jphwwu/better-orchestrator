package integration

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

type worktreeResult struct {
	testReceipt
	State  string `json:"worktree_state"`
	Path   string `json:"worktree_path"`
	Branch string `json:"branch"`
}

func TestWriterStartReceiptRecordsPendingWorktreeOnRetry(t *testing.T) {
	h := newSessionFixture(t)
	commitInitialFile(h)
	start := cliJSON[worktreeResult](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Write.", "--submission-id", "writer")
	if start.State != "pending" || start.WorkerID == "" || start.RequestID == "" || start.Path != "" || start.Branch != "" {
		t.Fatalf("writer admission = %+v", start)
	}
	cliJSON[testRequest](h, "wait", start.RequestID)
	retry := mcpJSON[worktreeResult](h, connectMCP(h), "start_worker", map[string]any{
		"repository": h.repo, "role": "writing", "task": "Write.", "submission_id": "writer",
	})
	if retry != start {
		t.Fatalf("retry = %+v, want the original receipt %+v", retry, start)
	}
}

func TestCLIWaitForWorktreeImmediatelyAfterStart(t *testing.T) {
	h := newSessionFixture(t)
	head := commitInitialFile(h)
	start := cliJSON[worktreeResult](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Write.")
	tree := cliJSON[worktreeResult](h, "wait-worktree", start.WorkerID)
	checkReadyCheckout(h, start, tree, head)
}

func TestPSMineToWriterWorktree(t *testing.T) {
	h := inClaudeConversation(newSessionFixture(t), deliveryOwnerSession)
	other := inClaudeConversation(h, deliveryOtherSession)
	head := commitInitialFile(h)
	start := func(owner *harness, name string) worktreeResult {
		return cliJSON[worktreeResult](owner, "start", "--repo", owner.repo, "--role", "writing", "--name", name, "--task", "Write.")
	}
	writers := map[string]worktreeResult{"first": start(h, "first"), "second": start(h, "second")}
	foreign := start(other, "foreign")
	out, stderr, err := cliOutput(h, "ps", "--mine")
	if err != nil || stderr != "" || !strings.Contains(out, "SHORT ID") || !strings.Contains(out, "better-orchestrator list") ||
		strings.Contains(out, "foreign") || strings.Contains(out, foreign.WorkerID) {
		t.Fatalf("ps --mine = %q, stderr %q, err %v", out, stderr, err)
	}
	list := cliJSON[core.WorkerList](h, "list")
	if len(list.Workers) != len(writers) {
		t.Fatalf("list returned %d workers, want %d", len(list.Workers), len(writers))
	}
	rejected := func(id string) string {
		stdout, diagnostic, err := cliOutput(h, "wait-worktree", id)
		if err == nil || stdout != "" || diagnostic == "" {
			t.Fatalf("rejected worker returned %q, stderr %q, err %v", stdout, diagnostic, err)
		}
		return diagnostic
	}
	for _, worker := range list.Workers {
		short := strings.TrimPrefix(worker.ID, "worker_")[:8]
		if !strings.Contains(out, short+"  "+worker.Name) || strings.Contains(out, worker.ID) {
			t.Fatalf("ps --mine does not show the short ID for %q: %s", worker.Name, out)
		}
		if diagnostic := rejected(short); !strings.Contains(diagnostic, "better-orchestrator list") || strings.Contains(diagnostic, worker.ID) {
			t.Fatalf("short ID diagnostic = %q", diagnostic)
		}
		tree := cliJSON[worktreeResult](h, "wait-worktree", worker.ID)
		checkReadyCheckout(h, writers[worker.Name], tree, head)
	}
	denied := rejected(foreign.WorkerID)
	if !strings.Contains(denied, "worker not found") || denied != rejected("worker_unknown") ||
		rejected(strings.TrimPrefix(foreign.WorkerID, "worker_")[:8]) != rejected("UNKNOWN1") {
		t.Fatal("wait-worktree distinguished a foreign worker from an unknown one")
	}
}

func checkReadyCheckout(h *harness, start, tree worktreeResult, head string) {
	h.t.Helper()
	if tree.State != "ready" || tree.WorkerID != start.WorkerID || tree.Path == "" || tree.Path == h.repo || tree.Branch == "" {
		h.t.Fatalf("worktree = %+v after %+v", tree, start)
	}
	gitInCheckout(h, tree.Path, "status")
	if got := gitInCheckout(h, tree.Path, "branch", "--show-current"); got != tree.Branch {
		h.t.Fatalf("current branch = %q, want %q", got, tree.Branch)
	}
	if got := gitInCheckout(h, tree.Path, "rev-parse", "HEAD"); got != head {
		h.t.Fatalf("writer HEAD = %q, want %q", got, head)
	}
}

func TestPrivateMCPWaitForWorktreeLeavesReplyPending(t *testing.T) {
	h := newSessionFixture(t)
	head := commitInitialFile(h)
	session := connectSession(h, "Writer", "--session", "writer")
	start := mcpJSON[worktreeResult](h, session, "start_worker", map[string]any{
		"repository": h.repo, "role": "writing", "task": "Write.",
	})
	if start.State != "pending" {
		t.Fatalf("private writer admission = %+v", start)
	}
	input := map[string]any{"worker_id": start.WorkerID}
	tree := mcpJSON[worktreeResult](h, session, "wait_for_worktree", input)
	checkReadyCheckout(h, start, tree, head)
	wait := func() core.CoordinatorRequest {
		return mcpJSON[core.CoordinatorRequest](h, session, "wait_for_reply", map[string]any{"request_id": start.RequestID})
	}
	reply := wait()
	if retry := mcpJSON[worktreeResult](h, session, "wait_for_worktree", input); retry != tree {
		t.Fatalf("late inspection = %+v, want %+v", retry, tree)
	}
	if again := wait(); reply.AckID == "" || again.AckID != reply.AckID || again.RequestID != start.RequestID {
		t.Fatalf("worktree wait consumed reply: %+v, %+v", reply, again)
	}
}

func TestSharedWorktreeWaitIsRepeatableAndChecksCurrentBranch(t *testing.T) {
	h := inClaudeConversation(newSessionFixture(t), deliveryOwnerSession)
	head := commitInitialFile(h)
	start := cliJSON[worktreeResult](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Write.")
	input := map[string]any{"worker_id": start.WorkerID}
	disconnect := sendUnobservedMCPCall(h, "wait_for_worktree", input)
	var unread bytes.Buffer
	cmd := h.command("wait-worktree", start.WorkerID)
	cmd.Stdout = &unread
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	session := connectMCP(h)
	tree := mcpJSON[worktreeResult](h, session, "wait_for_worktree", input)
	checkReadyCheckout(h, start, tree, head)
	disconnect()
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	var late worktreeResult
	if err := json.Unmarshal(unread.Bytes(), &late); err != nil || late != tree {
		t.Fatalf("late CLI read = %+v, %v, want %+v", late, err, tree)
	}
	other := inClaudeConversation(h, deliveryOtherSession)
	expectMCPRequestError(other, connectMCP(other), "wait_for_worktree", input, "worker not found")
	reply := cliJSON[core.CoordinatorRequest](h, "wait", start.RequestID)
	if reply.AckID == "" || reply.RequestID != start.RequestID || reply.Sequence != 1 {
		t.Fatalf("lost writer request: %+v", reply)
	}
	gitInCheckout(h, tree.Path, "switch", "--detach")
	expectMCPRequestError(h, session, "wait_for_worktree", input, "cannot verify")
	if out, _, err := cliOutput(h, "wait-worktree", start.WorkerID); err == nil || out != "" {
		t.Fatalf("detached checkout returned %q, %v", out, err)
	}
}

func TestWorktreeWaitWithOlderStartClient(t *testing.T) {
	h := newSessionFixture(t)
	head := commitInitialFile(h)
	older := withBinary(h, olderBinary(t))
	start := cliJSON[worktreeResult](older, "start", "--repo", h.repo, "--role", "writing", "--task", "Write.")
	checkReadyCheckout(h, start, cliJSON[worktreeResult](h, "wait-worktree", start.WorkerID), head)
}

func TestReadOnlyStartHasNoWorktreeState(t *testing.T) {
	h := newSessionFixture(t)
	commitInitialFile(h)
	start := cliJSON[worktreeResult](h, "start", "--repo", h.repo, "--task", "Read.")
	if start.State != "" || start.Path != "" || start.Branch != "" {
		t.Fatalf("read-only receipt = %+v", start)
	}
	expectMCPRequestError(h, connectMCP(h), "wait_for_worktree", map[string]any{"worker_id": start.WorkerID}, "only writing workers")
}
