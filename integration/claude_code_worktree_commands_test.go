package integration

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// A Claude Code writing worker reads, edits and commits on its own branch
// without an approval, and the commit reaches the model as a successful
// tool result; git push still asks.
func TestClaudeCodeWriterReadsAndCommitsWithoutApprovals(t *testing.T) {
	const reply = "Committed on the worker branch."
	steps := []struct {
		id, tool string
		input    claudePacket
	}{
		{"toolu_read", "Bash", claudePacket{"command": "sed -n 1p shared.txt", "description": "Read"}},
		{"toolu_status", "Bash", claudePacket{"command": "git status --short", "description": "Status"}},
		{"toolu_edit", "Edit", claudePacket{"file_path": "shared.txt", "old_string": "main", "new_string": "claude"}},
		{"toolu_commit", "Bash", claudePacket{"command": "git add -A && git commit -m 'Worker change'", "description": "Commit"}},
		{"toolu_push", "Bash", claudePacket{"command": "git push origin HEAD", "description": "Push"}},
	}
	setWorkerIdentity(t)
	var calls atomic.Int32
	h := newClaudeCodeHarness(t, func(w http.ResponseWriter, _ *http.Request, request claudeModelRequest) {
		call := calls.Add(1)
		if index := int(call) - 1; index < len(steps) {
			if index > 0 {
				previousID := steps[index-1].id
				if previousID == "toolu_commit" {
					expectClaudeCommitReport(t, request, previousID)
				} else {
					expectClaudeToolSuccess(t, request, previousID)
				}
			}
			step := steps[index]
			claudeSSE(w, request.Model, call, "tool_use", claudePacket{"type": "tool_use", "id": step.id, "name": step.tool, "input": step.input})
			return
		}
		claudeSSE(w, request.Model, call, "end_turn", claudePacket{"type": "text", "text": reply})
	})
	commitInitialFile(h)
	main := gitInCheckout(h, h.repo, "rev-parse", "HEAD")

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--role", "writing", "--ask-approvals", "--repo", h.repo, "--task", "Commit a change.")
	approval := waitForPendingApproval(h, receipt.RequestID, 1)
	if approval.Command != "git push origin HEAD" {
		t.Fatalf("the first approval is %q, want the push", approval.Command)
	}
	if code := approvalHTTP(h, filepath.Join(h.stateDir, "tui.sock"), approval.ID, "deny"); code != http.StatusOK {
		t.Fatalf("deny the push: HTTP %d", code)
	}

	status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID)
	if status.Status != "completed" || len(status.Approvals) != 1 {
		t.Fatalf("want only the push to ask, got %s with %+v (%s)", status.Status, status.Approvals, status.Error)
	}
	tree := waitForWritingCheckout(h, receipt.WorkerID)
	if subject := gitInCheckout(h, h.repo, "log", "-1", "--format=%s", tree.Branch); subject != "Worker change" {
		t.Errorf("branch head = %q, want the worker's commit", subject)
	}
	if contents := gitInCheckout(h, h.repo, "show", tree.Branch+":shared.txt"); contents != "claude" {
		t.Errorf("committed contents = %q", contents)
	}
	if head := gitInCheckout(h, h.repo, "rev-parse", "HEAD"); head != main {
		t.Errorf("main moved from %s to %s", main, head)
	}
}

// expectClaudeCommitReport checks that a brokered commit reached the model
// as a successful tool result carrying Git's output (ADR 0009, ticket 14).
func expectClaudeCommitReport(t *testing.T, request claudeModelRequest, id string) {
	t.Helper()
	text, isError, found := claudeToolResult(request, id)
	if !found {
		t.Errorf("the provider received no tool result for %s", id)
		return
	}
	if isError || !strings.Contains(text, "Git exit code 0") || !strings.Contains(text, "1 file changed") {
		t.Errorf("expected a successful tool result carrying the Git report for %s, got error=%v:\n%s", id, isError, text)
	}
}

// claudeToolResult returns the text and error flag of the tool result for
// id that the provider received.
func claudeToolResult(request claudeModelRequest, id string) (string, bool, bool) {
	for _, message := range request.Messages {
		for _, block := range message.Content {
			if message.Role != "user" || block.Type != "tool_result" || block.ToolUseID != id {
				continue
			}
			var text string
			if json.Unmarshal(block.Content, &text) != nil {
				var parts []struct{ Text string }
				_ = json.Unmarshal(block.Content, &parts)
				for _, part := range parts {
					text += part.Text
				}
			}
			return text, block.IsError, true
		}
	}
	return "", false, false
}
