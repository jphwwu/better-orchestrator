package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestCloseKeepsAnExecutableBitAfterAPassingCheck(t *testing.T) {
	h := newSessionFixture(t)
	if err := os.WriteFile(filepath.Join(h.repo, "launch.sh"), []byte("#!/bin/sh\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitInCheckout(h, h.repo, "add", "launch.sh")
	commitInitialFile(h)
	gitInCheckout(h, h.repo, "config", "core.filemode", "false")
	owner := inClaudeConversation(h, deliveryOwnerSession)
	writer := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--role", "writing", "--task", pendingQuestionTask, "--check", "test -x launch.sh")
	// Hold the fake writer until the mode has changed, then let the
	// service check the actual file in the writer's worktree.
	question := cliJSON[core.CoordinatorRequest](owner, "wait", writer.RequestID)
	if !question.AwaitingAnswer {
		t.Fatalf("question wait = %+v", question)
	}
	tree := findWritingCheckout(t, cliJSON[listedWorktrees](owner, "list"), writer.WorkerID)
	if err := os.Chmod(filepath.Join(tree.Path, "launch.sh"), 0755); err != nil {
		t.Fatal(err)
	}
	cliJSON[struct{}](owner, "answer", writer.RequestID, "--text", "Markdown")
	result := cliJSON[checkedRequest](owner, "wait", writer.RequestID, "--ack", question.AckID)
	if result.Status != "completed" || result.Check == nil || result.Check.Status != "passed" {
		t.Fatalf("check = %+v, status = %s", result.Check, result.Status)
	}
	if got := gitInCheckout(h, tree.Path, "ls-tree", "HEAD", "launch.sh"); !strings.HasPrefix(got, "100644 ") {
		t.Fatalf("committed script = %q", got)
	}
	if got := gitInCheckout(h, tree.Path, "status", "--porcelain"); got != "" {
		t.Fatalf("Git saw the mode change: %q", got)
	}

	// The first client never reads the reply. A CLI reader disconnects,
	// then a second MCP client reads before the next CLI reply is decoded.
	args := map[string]any{"worker_id": writer.WorkerID}
	disconnect := sendUnobservedMCPCall(owner, "close_worker", args)
	pollUntil(t, func() bool {
		return cliJSON[core.RequestStatus](owner, "status", writer.RequestID).WorkerClosed
	})
	disconnect()
	loseTargetedDelivery(t, owner, "close", writer.WorkerID)
	unread, err := owner.command("close", writer.WorkerID).Output()
	if err != nil {
		t.Fatal(err)
	}
	second := mcpJSON[closeWorktreeReceipt](owner, connectMCP(owner), "close_worker", args)
	var late closeWorktreeReceipt
	if err := json.Unmarshal(unread, &late); err != nil {
		t.Fatal(err)
	}
	for _, closed := range []closeWorktreeReceipt{late, second} {
		if closed.WorktreeRemoved || closed.BranchRemoved || !strings.Contains(closed.WorktreeKept, "committed tree") {
			t.Fatalf("close = %+v", closed)
		}
	}
	t.Run("older client", func(t *testing.T) {
		older := withBinary(owner, olderBinary(t))
		older.t = t
		closed := cliJSON[closeWorktreeReceipt](older, "close", writer.WorkerID)
		if closed.WorktreeRemoved || closed.BranchRemoved || !strings.Contains(closed.WorktreeKept, "committed tree") {
			t.Fatalf("older client close = %+v", closed)
		}
	})
	client := local.UserClientFor(local.SessionInfo{StateDir: h.stateDir})
	preview, err := client.PreviewCleanup(h.context, writer.WorkerID)
	if err != nil || preview.Token != "" || !strings.Contains(preview.Blocked, "committed tree") {
		t.Fatalf("cleanup preview = %+v, %v", preview, err)
	}
	if info, err := os.Stat(filepath.Join(tree.Path, "launch.sh")); err != nil || info.Mode()&0100 == 0 {
		t.Fatalf("lost executable script: %v, %v", info, err)
	}
	gitInCheckout(h, h.repo, "show-ref", "--verify", "refs/heads/"+tree.Branch)
}
