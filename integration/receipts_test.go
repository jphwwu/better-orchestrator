package integration

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestCLIRecoversLostMCPReceiptForQueuedRequest(t *testing.T) {
	const firstTask = "Hold the worker busy."
	const followUp = "Continue with the queued follow-up."
	const followUpReply = "Queued follow-up finished."
	const submissionID = "queued-follow-up-1"

	release := make(chan struct{})
	var runs atomic.Int32
	h := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		messages, err := modelUserMessages(r)
		if err != nil || len(messages) == 0 {
			http.Error(w, "expected a user message", http.StatusBadRequest)
			return
		}

		switch messages[len(messages)-1] {
		case firstTask:
			select {
			case <-release:
				conversationReply(w, "initial", "Original request finished.")
			case <-r.Context().Done():
			}
		case followUp:
			runs.Add(1)
			conversationReply(w, "follow-up", followUpReply)
		default:
			http.Error(w, "unexpected task", http.StatusBadRequest)
		}
	}))

	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", firstTask)
	disconnect := sendUnobservedMCPCall(h, "submit_request", map[string]any{
		"worker_id": first.WorkerID, "task": followUp, "submission_id": submissionID,
	})
	accepted := waitForLatestReceipt(h, first)
	disconnect()

	session := connectMCP(h)
	mcpRetry, retry := concurrentReceipts(h, session, "submit_request", map[string]any{
		"worker_id": first.WorkerID, "task": followUp, "submission_id": submissionID,
	}, "submit", "--worker", first.WorkerID, "--task", followUp, "--submission-id", submissionID)
	if retry != accepted || mcpRetry != accepted {
		t.Fatalf("CLI receipt = %+v, MCP retry receipt = %+v, accepted MCP receipt = %+v", retry, mcpRetry, accepted)
	}
	if queued := cliJSON[testRequest](h, "status", retry.RequestID); queued.testReceipt != accepted || queued.Status != "queued" {
		t.Fatalf("expected the accepted receipt to identify a queued request, got %+v", queued)
	}

	close(release)
	result := cliJSON[testRequest](h, "wait", retry.RequestID)
	mcpResult := mcpJSON[testRequest](h, session, "wait_for_reply", map[string]any{"request_id": accepted.RequestID})
	if result != mcpResult || result.testReceipt != accepted || result.Status != "completed" || result.Reply != followUpReply {
		t.Fatalf("CLI result = %+v, MCP result = %+v", result, mcpResult)
	}

	fresh := cliJSON[testReceipt](h, "submit", "--worker", first.WorkerID, "--task", followUp, "--submission-id", "another-follow-up")
	if fresh == retry {
		t.Fatalf("fresh submission reused the receipt %+v", retry)
	}
	if result := cliJSON[testRequest](h, "wait", fresh.RequestID); result.Reply != followUpReply {
		t.Fatalf("fresh submission result = %+v", result)
	}
	if count := runs.Load(); count != 2 {
		t.Fatalf("model executed the twice-submitted task %d times, want one run per distinct submission ID", count)
	}
}

func TestStartReceiptsCarryTheRuntimeThroughCLIAndMCPAndReplay(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	session := connectMCP(h)
	const submission = "runtime-receipt-1"
	input := map[string]any{"repository": h.repo, "task": independent, "submission_id": submission}

	mcpReceipt := mcpJSON[testReceipt](h, session, "start_worker", input)
	if mcpReceipt.Runtime != "codex" {
		t.Fatalf("MCP receipt runtime = %q, want codex: %+v", mcpReceipt.Runtime, mcpReceipt)
	}
	cliReceipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", independent, "--submission-id", submission)
	if cliReceipt != mcpReceipt {
		t.Fatalf("CLI receipt = %+v, MCP receipt = %+v", cliReceipt, mcpReceipt)
	}
	for _, retry := range []testReceipt{
		mcpJSON[testReceipt](h, session, "start_worker", input),
		cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", independent, "--submission-id", submission),
	} {
		if retry != mcpReceipt {
			t.Fatalf("replayed receipt = %+v, want %+v", retry, mcpReceipt)
		}
	}
}

func TestAReusedSubmissionIDWithADifferentRuntimeIsRejected(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	session := connectMCP(h)
	const submission = "runtime-conflict-1"
	input := map[string]any{"repository": h.repo, "task": independent, "submission_id": submission}

	original := mcpJSON[testReceipt](h, session, "start_worker", input)
	input["runtime"] = "opencode"
	expectMCPRequestError(h, session, "start_worker", input, "different submission")

	if retry := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
		"repository": h.repo, "task": independent, "submission_id": submission,
	}); retry != original {
		t.Fatalf("the original submission stopped replaying its receipt: %+v", retry)
	}
}

func TestOpenCodeAndClaudeCodeReceiptsCarryTheirRuntime(t *testing.T) {
	open := newOpenCodeFixture(t)
	openSession := connectMCP(open)
	openReceipt := mcpJSON[testReceipt](open, openSession, "start_worker", map[string]any{
		"repository": open.repo, "runtime": "opencode", "task": "Review the runtime receipt.", "submission_id": "open-receipt-1",
	})
	if openReceipt.Runtime != "opencode" {
		t.Fatalf("OpenCode receipt runtime = %q, want opencode: %+v", openReceipt.Runtime, openReceipt)
	}
	openRetry := cliJSON[testReceipt](open, "start", "--runtime", "opencode", "--repo", open.repo,
		"--task", "Review the runtime receipt.", "--submission-id", "open-receipt-1")
	if openRetry != openReceipt {
		t.Fatalf("OpenCode replay = %+v, want %+v", openRetry, openReceipt)
	}

	claude := newClaudeCodeHarness(t, func(w http.ResponseWriter, _ *http.Request, _ claudeModelRequest) {
		claudeSSE(w, "claude-sonnet-4-6", 1, "end_turn", claudePacket{"type": "text", "text": "Claude review complete."})
	})
	claudeSession := connectMCP(claude)
	claudeInput := map[string]any{"repository": claude.repo, "runtime": "claude-code",
		"task": "Review with Claude Code.", "submission_id": "claude-receipt-1"}
	claudeReceipt := mcpJSON[testReceipt](claude, claudeSession, "start_worker", claudeInput)
	if claudeReceipt.Runtime != "claude-code" {
		t.Fatalf("MCP Claude Code receipt runtime = %q, want claude-code: %+v", claudeReceipt.Runtime, claudeReceipt)
	}
	if cliRetry := cliJSON[testReceipt](claude, "start", "--runtime", "claude-code", "--repo", claude.repo,
		"--task", "Review with Claude Code.", "--submission-id", "claude-receipt-1"); cliRetry != claudeReceipt {
		t.Fatalf("CLI Claude Code replay = %+v, MCP receipt = %+v", cliRetry, claudeReceipt)
	}
	if result := cliJSON[core.Request](claude, "wait", claudeReceipt.RequestID); result.Status != "completed" {
		t.Fatalf("Claude Code request behind the receipt failed: %+v", result)
	}
}

func TestRuntimeStartupFailuresAreQueryableByRequestID(t *testing.T) {
	t.Setenv("BO_TEST_INCOMPATIBLE_OPENCODE", "1")
	h := newOpenCodeFixture(t)
	commitInitialFile(h)
	before := gitInCheckout(h, h.repo, "worktree", "list", "--porcelain")
	branches := gitInCheckout(h, h.repo, "branch", "--list")
	session := connectSession(h, "Startup failure")
	input := map[string]any{
		"repository": h.repo, "runtime": "opencode", "role": "writing",
		"task": "Never deliver this task.", "submission_id": "startup-failure-1",
	}

	receipt := mcpJSON[testReceipt](h, session, "start_worker", input)
	if receipt.Runtime != "opencode" {
		t.Fatalf("startup failure receipt runtime = %q, want opencode: %+v", receipt.Runtime, receipt)
	}
	result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": receipt.RequestID})
	if result.Status != "failed" || !strings.Contains(result.Error, "incompatible OpenCode version") {
		t.Fatalf("startup failure result = %+v", result)
	}
	status := mcpJSON[core.RequestStatus](h, session, "request_status", map[string]any{"request_id": receipt.RequestID})
	if status.Runtime != core.RuntimeOpenCode || status.Status != "failed" || status.Worktree != nil || !status.WorktreeRemoved {
		t.Fatalf("startup failure status = %+v", status)
	}

	workers := mcpJSON[core.WorkerList](h, session, "list_workers", struct{}{}).Workers
	if len(workers) != 0 {
		t.Fatalf("failed start left a worker: %+v", workers)
	}
	if after := gitInCheckout(h, h.repo, "worktree", "list", "--porcelain"); after != before {
		t.Fatalf("start failure left a worktree: %s", after)
	}
	if after := gitInCheckout(h, h.repo, "branch", "--list"); after != branches {
		t.Fatalf("start failure left a branch: %s", after)
	}

	if retry := mcpJSON[testReceipt](h, session, "start_worker", input); retry != receipt {
		t.Fatalf("retry after startup failure = %+v, want the original receipt %+v", retry, receipt)
	}
	fresh := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
		"repository": h.repo, "runtime": "opencode", "role": "writing",
		"task": "Never deliver this task.", "submission_id": "startup-failure-2",
	})
	if fresh == receipt {
		t.Fatalf("fresh submission reused the failed receipt: %+v", fresh)
	}
	if freshResult := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": fresh.RequestID}); freshResult.Status != "failed" {
		t.Fatalf("fresh submission did not attempt a new start: %+v", freshResult)
	}

	expectMCPRequestError(h, session, "start_worker", map[string]any{
		"repository": h.repo, "runtime": "bogus", "task": "Never validated.",
	}, "unsupported worker runtime")
}

func TestConcurrentWritingStartsShareOneWorkerAndCheckout(t *testing.T) {
	const task = "Start the writing worker."
	const submissionID = "writing-start-1"

	started := make(chan struct{})
	release := make(chan struct{})
	var runs atomic.Int32
	h := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if runs.Add(1) == 1 {
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		scriptedReply(w, r)
	}))
	commitInitialFile(h)

	session := connectMCP(h)
	mcpReceipt, cliReceipt := concurrentReceipts(h, session, "start_worker", map[string]any{
		"repository": h.repo, "task": task, "role": "writing", "submission_id": submissionID,
	}, "start", "--repo", h.repo, "--task", task, "--role", "writing", "--submission-id", submissionID)
	if mcpReceipt != cliReceipt || cliReceipt.WorkerID == "" || cliReceipt.RequestID == "" {
		t.Fatalf("concurrent receipts differ: MCP %+v, CLI %+v", mcpReceipt, cliReceipt)
	}

	waitForWritingCheckout(h, cliReceipt.WorkerID)
	listing := cliJSON[listedWorktrees](h, "list")
	if len(listing.Workers) != 1 {
		t.Fatalf("expected one accepted worker, got %+v", listing)
	}
	findWritingCheckout(t, listing, cliReceipt.WorkerID)
	if checkouts := gitInCheckout(h, h.repo, "worktree", "list", "--porcelain"); strings.Count(checkouts, "worktree ") != 2 {
		t.Fatalf("expected the source and one writing checkout, got:\n%s", checkouts)
	}

	conflict, err := h.command("start", "--repo", h.repo, "--task", "Different task.", "--role", "writing", "--submission-id", submissionID).CombinedOutput()
	if err == nil || !strings.Contains(string(conflict), "different submission") {
		t.Fatalf("reusing a submission ID for a different task should fail, got %v: %s", err, conflict)
	}

	select {
	case <-started:
	case <-h.context.Done():
		t.Fatal("accepted worker did not reach the model")
	}
	fresh := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", task, "--role", "writing", "--submission-id", "writing-start-2")
	if fresh.WorkerID == cliReceipt.WorkerID || fresh.RequestID == cliReceipt.RequestID {
		t.Fatalf("fresh submission reused a worker or request ID: %+v and %+v", cliReceipt, fresh)
	}
	if result := cliJSON[testRequest](h, "wait", fresh.RequestID); result.Status != "completed" || result.Reply != reply {
		t.Fatalf("fresh submission did not finish while the original was held: %+v", result)
	}

	close(release)
	if result := cliJSON[testRequest](h, "wait", cliReceipt.RequestID); result.Status != "completed" || result.Reply != reply {
		t.Fatalf("original submission result = %+v", result)
	}
	if count := runs.Load(); count != 2 {
		t.Fatalf("model executed the task %d times, want one run per distinct submission ID", count)
	}
}

func concurrentReceipts(h *harness, session *mcp.ClientSession, tool string, arguments any, cliArgs ...string) (testReceipt, testReceipt) {
	h.t.Helper()

	type outcome struct {
		output []byte
		err    error
	}
	completed := make(chan outcome, 1)
	go func() {
		output, err := h.command(cliArgs...).CombinedOutput()
		completed <- outcome{output: output, err: err}
	}()

	mcpReceipt := mcpJSON[testReceipt](h, session, tool, arguments)
	cli := <-completed
	if cli.err != nil {
		h.t.Fatalf("CLI %v: %v\n%s", cliArgs, cli.err, cli.output)
	}

	var cliReceipt testReceipt
	if err := json.Unmarshal(cli.output, &cliReceipt); err != nil {
		h.t.Fatalf("decode CLI %v: %v\n%s", cliArgs, err, cli.output)
	}

	return mcpReceipt, cliReceipt
}

func sendUnobservedMCPCall(h *harness, name string, arguments map[string]any) func() {
	h.t.Helper()

	command := h.command("mcp", "--shared")
	stdin, err := command.StdinPipe()
	if err != nil {
		h.t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		h.t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		h.t.Fatal(err)
	}
	disconnect := sync.OnceFunc(func() {
		_ = stdout.Close()
		_ = stdin.Close()
		_ = command.Process.Kill()
		_ = command.Wait()
	})
	h.t.Cleanup(disconnect)

	encoder := json.NewEncoder(stdin)
	send := func(message map[string]any) {
		message["jsonrpc"] = "2.0"
		if err := encoder.Encode(message); err != nil {
			h.t.Fatal(err)
		}
	}
	send(map[string]any{
		"id": 1, "method": "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-06-18", "capabilities": struct{}{},
			"clientInfo": map[string]string{"name": "receipt-loss-test", "version": "1"},
		},
	})

	var initialized struct {
		Result json.RawMessage
	}
	if err := json.NewDecoder(stdout).Decode(&initialized); err != nil || len(initialized.Result) == 0 {
		h.t.Fatalf("initialize MCP: result = %s, error = %v", initialized.Result, err)
	}

	send(map[string]any{"method": "notifications/initialized"})
	send(map[string]any{
		"id": 2, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": arguments},
	})
	// Leave the tool response unread. Only the CLI observes acceptance.
	return disconnect
}

func waitForLatestReceipt(h *harness, first testReceipt) testReceipt {
	h.t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()

	for {
		listing := cliJSON[struct {
			Workers []struct {
				ID              string `json:"id"`
				LatestRequestID string `json:"latest_request_id"`
				Runtime         string `json:"runtime"`
			} `json:"workers"`
		}](h, "list")
		for _, worker := range listing.Workers {
			if worker.ID == first.WorkerID && worker.LatestRequestID != first.RequestID {
				return testReceipt{WorkerID: worker.ID, RequestID: worker.LatestRequestID, Runtime: worker.Runtime}
			}
		}

		select {
		case <-deadline.C:
			h.t.Fatal("MCP submission did not appear in the worker's request list")
		case <-tick.C:
		}
	}
}
