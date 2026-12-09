package integration

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The owner dismisses findings over the CLI and the shared MCP; another
// conversation is refused on both.
func TestDismissFindingOverCLIAndMCPOnlyForTheOwner(t *testing.T) {
	const findings = `{"verdict":"findings","findings":[{"file":"shared.txt","message":"Use a tab."},{"file":"shared.txt","message":"Use 42."}]}`
	steps := []struct{ expect, command, reply string }{
		{"Implement the answer", "printf '41\\n' > shared.txt", ""},
		{"step-1", "", "Implemented."},
		{"Independently review", "cat unstaged.patch", ""},
		{"+41", "", findings},
	}
	var calls atomic.Int32
	h := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/responses") {
			http.NotFound(w, r)
			return
		}
		i := int(calls.Add(1)) - 1
		body, err := io.ReadAll(r.Body)
		if err != nil || i >= len(steps) || !strings.Contains(string(body), steps[i].expect) {
			t.Errorf("unexpected scripted provider request at step %d", i+1)
			http.Error(w, "unexpected scripted turn", http.StatusBadRequest)
			return
		}
		step := steps[i]
		id := fmt.Sprintf("step-%d", i+1)
		if step.command == "" {
			conversationReply(w, id, step.reply)
			return
		}
		args, err := json.Marshal(map[string]any{"cmd": step.command, "login": false})
		if err != nil {
			t.Error(err)
			http.Error(w, "command", http.StatusInternalServerError)
			return
		}
		writeResponse(w, "response-"+id, map[string]any{"id": "function-" + id, "type": "function_call", "name": "exec_command", "call_id": id, "arguments": string(args)})
	}))
	commitInitialFile(h)
	owner, foreign := inCodexThread(h, deliveryOwnerSession), inCodexThread(h, deliveryOtherSession)
	writer := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--role", "writing", "--task", "Implement the answer",
		"--reviewer-runtime", "codex", "--conversation-label", "Layout")
	original := cliJSON[core.Request](owner, "wait", writer.RequestID)
	verdict := cliJSON[core.Request](owner, "wait", original.Review.ReviewerRequestID)
	if verdict.Review == nil || len(verdict.Review.Findings) != 2 {
		t.Fatalf("review verdict: %+v", verdict.Review)
	}
	tab, answer := verdict.Review.Findings[0].ID, verdict.Review.Findings[1].ID

	output, err := foreign.command("dismiss", writer.RequestID, tab, "--reason", "Not mine.").CombinedOutput()
	if err == nil || !strings.Contains(string(output), "worker belongs to another conversation") {
		t.Fatalf("foreign CLI dismissal = %q, %v", output, err)
	}
	foreignSession := connectMCP(foreign)
	refused, err := foreignSession.CallTool(h.context, &mcp.CallToolParams{Name: "dismiss_finding",
		Arguments: map[string]any{"request_id": writer.RequestID, "finding_id": answer, "reason": "Not mine."}})
	if err != nil || !refused.IsError {
		t.Fatalf("foreign MCP dismissal = %+v, %v", refused, err)
	}

	dismissed := cliJSON[core.FindingDismissal](owner, "dismiss", writer.RequestID, tab, "--reason", "A follow-up asked for a folded section.")
	if dismissed.FindingID != tab || dismissed.ConversationLabel != "Layout" {
		t.Fatalf("CLI dismissal = %+v", dismissed)
	}
	mcpJSON[core.FindingDismissal](h, connectMCP(owner), "dismiss_finding", map[string]any{
		"request_id": verdict.RequestID, "finding_id": answer, "reason": "Out of scope.",
	})

	status := cliJSON[core.CoordinatorRequest](owner, "status", writer.RequestID)
	if len(status.Review.Dismissals) != 2 || len(status.Review.Findings) != 2 {
		t.Fatalf("status review = %+v", status.Review)
	}
	if got, ok := status.Review.Dismissal(answer); !ok || got.Reason != "Out of scope." || got.Dismisser() != "conversation Layout" {
		t.Fatalf("MCP dismissal in status = %+v", status.Review.Dismissals)
	}
}
