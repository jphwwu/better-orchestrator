package integration

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestCLICloseArchivesOwnedIdleWorkerAndKeepsStatus(t *testing.T) {
	h := newSessionFixture(t)
	owner := inCodexThread(h, deliveryOwnerSession)
	receipt := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", independent)
	finished := cliJSON[core.Request](owner, "wait", receipt.RequestID)
	for range 2 {
		assertArchiveReceipt(t, cliJSON[archiveReceipt](owner, "close", receipt.WorkerID), receipt.WorkerID, filepath.Base(h.repo))
	}

	if workers := cliJSON[core.WorkerList](owner, "list"); len(workers.Workers) != 0 {
		t.Fatalf("closed worker still listed: %+v", workers)
	}
	status := cliJSON[core.RequestStatus](owner, "status", receipt.RequestID)
	if !status.WorkerClosed || status.Status != "completed" || status.Reply == "" || status.Reply != finished.Reply {
		t.Fatalf("retained request: %+v", status)
	}
	requireCoordinatorArchive(t, h.stateDir, receipt.WorkerID)
}

func TestMCPCloseArchivesOwnedIdleWorkerAndKeepsRequestStatus(t *testing.T) {
	for _, mode := range []string{"private", "shared"} {
		t.Run(mode, func(t *testing.T) {
			h := inClaudeConversation(newSessionFixture(t), deliveryOwnerSession)
			args := []string{"--session", "close-example"}
			if mode == "shared" {
				args = []string{"--shared"}
			}
			session := connectSession(h, "Owner", args...)
			receipt := mcpJSON[testReceipt](h, session, "start_worker", map[string]string{"repository": h.repo, "task": independent})
			request := map[string]string{"request_id": receipt.RequestID}
			finished := mcpJSON[core.Request](h, session, "wait_for_reply", request)
			for range 2 {
				result := mcpJSON[archiveReceipt](h, session, "close_worker", map[string]string{"worker_id": receipt.WorkerID})
				assertArchiveReceipt(t, result, receipt.WorkerID, filepath.Base(h.repo))
			}

			if workers := mcpJSON[core.WorkerList](h, session, "list_workers", struct{}{}); len(workers.Workers) != 0 {
				t.Fatalf("closed worker still listed: %+v", workers)
			}
			status := mcpJSON[core.RequestStatus](h, session, "request_status", request)
			if !status.WorkerClosed || status.Status != "completed" || status.Reply == "" || status.Reply != finished.Reply {
				t.Fatalf("retained request: %+v", status)
			}
			dir := h.stateDir
			if mode == "private" {
				dir = mcpJSON[sessionInfo](h, session, "session_info", struct{}{}).StateDir
			}
			requireCoordinatorArchive(t, dir, receipt.WorkerID)
		})
	}
}

type archiveReceipt struct {
	WorkerID string `json:"worker_id"`
	Name     string `json:"name"`
	Message  string `json:"message"`
}

func assertArchiveReceipt(t *testing.T, result archiveReceipt, workerID, name string) {
	t.Helper()
	if result.WorkerID != workerID || result.Name != name || !strings.Contains(result.Message, "in the archive (TUI Ctrl+Y)") {
		t.Fatalf("close result = %+v, want archive confirmation for %q (%s)", result, name, workerID)
	}
}

func TestCLICloseWaitsForCancellation(t *testing.T) {
	h := newSessionFixture(t)
	owner := inCodexThread(h, deliveryOwnerSession)
	const name = "Cancel and archive"
	started := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--name", name, "--task", missingAckTask)
	pollUntil(t, func() bool {
		return cliJSON[testRequest](owner, "status", started.RequestID).Reply == partialReply
	})
	cliJSON[cancelReceipt](owner, "cancel", started.WorkerID)

	output, err := owner.command("close", started.WorkerID).CombinedOutput()
	if err == nil || !strings.Contains(string(output), "--wait") {
		t.Errorf("close while canceling = %q, %v, want --wait advice", output, err)
	}

	result := cliJSON[archiveReceipt](owner, "close", started.WorkerID, "--wait")
	assertArchiveReceipt(t, result, started.WorkerID, name)
	requireCoordinatorArchive(t, h.stateDir, started.WorkerID)
}

func requireCoordinatorArchive(t *testing.T, dir, workerID string) {
	t.Helper()
	archive, err := core.ReadArchive(dir)
	if err != nil || len(archive) != 1 || archive[0].Worker.ID != workerID || archive[0].Worker.ClosedBy != core.Coordinator {
		t.Fatalf("archive = %+v, error = %v", archive, err)
	}
}

// A private session cannot reach another session's worker at all:
// TestEachMCPSessionOwnsPrivateWorkers covers close_worker there.
func TestCloseRefusesForeignAndUnownedWorkersOfTheSharedService(t *testing.T) {
	h := newSessionFixture(t)
	caller := inCodexThread(h, deliveryOwnerSession)
	session := connectSession(caller, "Caller", "--shared")

	reasons := []string{"another conversation", "no owning conversation"}
	for index, owner := range []*harness{inClaudeConversation(h, deliveryOtherSession), inClaudeConversation(h, "")} {
		receipt := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", independent)
		cliJSON[core.Request](owner, "wait", receipt.RequestID)
		before := cliJSON[core.WorkerList](caller, "list", "--all")

		output, err := caller.command("close", receipt.WorkerID).CombinedOutput()
		if err == nil || !strings.Contains(string(output), reasons[index]) {
			t.Fatalf("CLI refusal = %q, %v", output, err)
		}
		expectMCPRequestError(h, session, "close_worker", map[string]string{"worker_id": receipt.WorkerID}, reasons[index])

		if index == 0 {
			anonymous := inClaudeConversation(h, "")
			stdout, stderr, err := cliOutput(anonymous, "close", receipt.WorkerID)
			if err == nil || stdout != "" || !strings.Contains(stderr, "close requires a conversation identity") ||
				!strings.Contains(stderr, "press F1, and confirm with Enter") || strings.Contains(stderr, "claim") {
				t.Fatalf("unidentified CLI refusal for an owned worker: stdout %q, stderr %q, exit %v", stdout, stderr, err)
			}
		}

		if after := cliJSON[core.WorkerList](caller, "list", "--all"); len(after.Workers) != index+1 || !reflect.DeepEqual(before, after) {
			t.Fatalf("refused closes changed workers: before %+v, after %+v", before, after)
		}
	}
}

const (
	closeWorkerKey = "\x1bOP"
	openArchiveKey = "\x1b[23~"
)

func TestClosingReadyWorkerStopsProcessAndPreservesHistory(t *testing.T) {
	directory := t.TempDir()
	pidFile := filepath.Join(directory, "worker.pid")
	wrapper := filepath.Join(directory, "codex")
	script := "#!/bin/sh\nprintf '%s' \"$$\" > " + shellPath(pidFile) + "\nexec " + shellPath(harnessCodexBinary(t)) + " \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_TEST_CODEX", wrapper)

	h := newHarness(t, http.HandlerFunc(scriptedReply))
	commitInitialFile(h)
	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Save this conversation.")
	reply := cliJSON[core.Request](h, "wait", receipt.RequestID)
	if reply.Status != "completed" || reply.Reply == "" {
		t.Fatalf("fixture worker did not complete its first request: %+v", reply)
	}

	checkout := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), receipt.WorkerID)
	pid, err := strconv.Atoi(readFile(t, pidFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("fixture worker did not keep an idle process: %v", err)
	}

	terminal := openTerminalWith(h, 25, 50, "tui")
	terminal.expectConversation(h.context, t, h.repo)
	terminal.typeKeys(t, closeWorkerKey)
	terminal.expect(h.context, t, "Confirm close")
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("opening the confirmation stopped the worker: %v", err)
	}
	afterConfirmation := len(terminal.contents())
	terminal.typeKeys(t, "\x1b")
	terminal.expectAfter(h.context, t, afterConfirmation, "Message this worker")
	terminal.typeKeys(t, closeWorkerKey)
	terminal.expect(h.context, t, "Enter close worker")
	terminal.typeKeys(t, "\r")
	terminal.expect(h.context, t, "Worker closed")
	terminal.expectScreen(t, 25, 50, "empty session with the closed worker in the archive",
		screenHas("No live workers in this session", "1 closed worker"))
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("closed worker process remains: %v", err)
	}
	// The worker changed nothing, so closing removes its worktree (ticket 09).
	if _, err := os.Stat(checkout.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("closing kept the unchanged worktree: %v", err)
	}

	checkHistory := func() {
		t.Helper()
		workers := cliJSON[core.WorkerList](h, "list")
		status := cliJSON[core.RequestStatus](h, "status", receipt.RequestID)
		if len(workers.Workers) != 0 || !status.WorkerClosed || status.Status != reply.Status || status.Reply != reply.Reply {
			t.Fatalf("workers = %+v, retained request = %+v", workers, status)
		}
	}
	checkHistory()
	terminal.detach(h.context, t)
	h.crash()
	h.startService()
	checkHistory()

	archive := openTerminalWith(h, 25, 50, "tui")
	archive.expect(h.context, t, "archive")
	archive.typeKeys(t, openArchiveKey)
	archive.expect(h.context, t, "Worker archive")
	archive.expect(h.context, t, "Enter open")
	archive.typeKeys(t, "\r")
	archive.expect(h.context, t, "Archived conversation")
	archive.expect(h.context, t, "Closed by the user")
	archive.expect(h.context, t, "Save this conversation.")
	archive.expect(h.context, t, reply.Reply)

	out, err := h.command("submit", "--worker", receipt.WorkerID, "--task", "Reopen it.").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "worker was closed") {
		t.Fatalf("closed worker accepted a new request: %v: %s", err, out)
	}
}

func TestArchiveOpensConversationFromStoppedPrivateSession(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	owner := connectSession(h, "Private example", "--session", "archive-example")
	receipt := mcpJSON[testReceipt](h, owner, "start_worker", map[string]any{
		"repository": h.repo, "name": "Archived worker", "task": "Keep me after the session ends.",
	})
	mcpJSON[core.Request](h, owner, "wait_for_reply", map[string]any{"request_id": receipt.RequestID})

	info := mcpJSON[sessionInfo](h, owner, "session_info", struct{}{})
	client := local.UserClientFor(local.SessionInfo{StateDir: info.StateDir})
	if err := client.CloseWorker(h.context, receipt.WorkerID); err != nil {
		t.Fatal(err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, func() bool {
		_, err := os.Stat(filepath.Join(info.StateDir, "tui.sock"))
		return errors.Is(err, os.ErrNotExist)
	})

	terminal := openTerminal(h)
	terminal.expect(h.context, t, ctrlLabel("Y")+" archive")
	terminal.typeKeys(t, openArchiveKey)
	terminal.expect(h.context, t, "Archived worker · Private example")
	terminal.typeKeys(t, "\r")
	terminal.expect(h.context, t, "Archived conversation")
	terminal.expect(h.context, t, "Keep me after the session ends.")
	terminal.expect(h.context, t, reply)
}

func TestAgentCloseRefusesABusyWorkerAndLeavesItsWorkRunning(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	h := newHarness(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			return
		}

		select {
		case <-entered:
		default:
			close(entered)
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	owner := inCodexThread(h, deliveryOwnerSession)

	active := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", "Keep working until released.")
	select {
	case <-entered:
	case <-h.context.Done():
		t.Fatal("worker did not reach the model")
	}

	output, err := owner.command("close", active.WorkerID).CombinedOutput()
	if err == nil || !strings.Contains(string(output), "use cancel") {
		t.Fatalf("close of a working worker = %q, %v", output, err)
	}

	queued := cliJSON[testReceipt](owner, "submit", "--worker", active.WorkerID, "--task", "Queued follow-up.")
	output, err = owner.command("close", active.WorkerID).CombinedOutput()
	if err == nil || !strings.Contains(string(output), "queued request") {
		t.Fatalf("close of a worker with a queued request = %q, %v", output, err)
	}

	if status := cliJSON[core.RequestStatus](owner, "status", queued.RequestID); status.WorkerClosed || status.Status != "queued" {
		t.Fatalf("refused close changed the queued request: %+v", status)
	}
	if status := cliJSON[core.RequestStatus](owner, "status", active.RequestID); status.WorkerClosed || status.Status != "working" {
		t.Fatalf("refused close changed the active request: %+v", status)
	}
}

func TestClosingBusyWorkerCancelsItsQueue(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	h := newHarness(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			return
		}

		select {
		case <-entered:
		default:
			close(entered)
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))

	active := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", "Wait for the worker to close.")
	select {
	case <-entered:
	case <-h.context.Done():
		t.Fatal("worker did not reach the model")
	}

	queued := cliJSON[testReceipt](h, "submit", "--worker", active.WorkerID, "--task", "Queued follow-up.")
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", h.stateDir)
	client, err := local.UserClient()
	if err != nil {
		t.Fatal(err)
	}
	if err := client.CloseWorker(h.context, active.WorkerID); err != nil {
		t.Fatal(err)
	}
	if err := client.CloseWorker(h.context, active.WorkerID); err != nil {
		t.Fatalf("repeated close: %v", err)
	}

	for _, receipt := range []testReceipt{active, queued} {
		status := cliJSON[core.RequestStatus](h, "status", receipt.RequestID)
		if status.Status != "canceled" || !status.WorkerClosed {
			t.Fatalf("request survived worker closure: %+v", status)
		}
	}
}

type closeWorktreeReceipt struct {
	archiveReceipt
	WorktreeRemoved bool   `json:"worktree_removed"`
	BranchRemoved   bool   `json:"branch_removed"`
	WorktreeKept    string `json:"worktree_kept"`
}

func TestCloseRemovesAnUnchangedWritersWorktreeAndKeepsOneWithWork(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	commitInitialFile(h)
	owner := inCodexThread(h, deliveryOwnerSession)
	session := connectSession(owner, "Owner", "--shared")

	empty := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--role", "writing", "--task", "Change nothing.")
	cliJSON[core.Request](owner, "wait", empty.RequestID)
	emptyTree := findWritingCheckout(t, cliJSON[listedWorktrees](owner, "list", "--all"), empty.WorkerID)

	result := cliJSON[closeWorktreeReceipt](owner, "close", empty.WorkerID)
	if !result.WorktreeRemoved || !result.BranchRemoved || !strings.Contains(result.Message, "Removed its unchanged worktree "+emptyTree.Path) {
		t.Fatalf("CLI close of an unchanged writer = %+v", result)
	}
	if _, err := os.Lstat(emptyTree.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the unchanged worktree remains: %v", err)
	}
	if branches := gitInCheckout(h, h.repo, "branch", "--list", emptyTree.Branch); branches != "" {
		t.Fatalf("the unchanged writer's branch remains: %q", branches)
	}

	changed := mcpJSON[testReceipt](owner, session, "start_worker", map[string]any{
		"repository": h.repo, "role": "writing", "task": "Change something.",
	})
	mcpJSON[core.Request](owner, session, "wait_for_reply", map[string]any{"request_id": changed.RequestID})
	changedTree := findWritingCheckout(t, mcpJSON[listedWorktrees](owner, session, "list_workers", map[string]any{"all": true}), changed.WorkerID)
	notes := filepath.Join(changedTree.Path, "notes.txt")
	if err := os.WriteFile(notes, []byte("work"), 0600); err != nil {
		t.Fatal(err)
	}

	kept := mcpJSON[closeWorktreeReceipt](owner, session, "close_worker", map[string]string{"worker_id": changed.WorkerID})
	if kept.WorktreeRemoved || !strings.Contains(kept.WorktreeKept, "uncommitted files") ||
		!strings.Contains(kept.Message, "Kept its worktree "+changedTree.Path) {
		t.Fatalf("MCP close of a writer with an untracked file = %+v", kept)
	}
	if got := readFile(t, notes); got != "work" {
		t.Fatalf("the writer's file = %q", got)
	}
	gitInCheckout(h, h.repo, "show-ref", "--verify", "refs/heads/"+changedTree.Branch)
}

func TestCloseKeepsLocalWriterOutputUntilCollected(t *testing.T) {
	const task = "Prepare a patch for another checkout."
	release := make(chan struct{})
	close(release)
	h := newHarness(t, writingModel(map[string]string{
		task: `mkdir .bo-out && printf '*\n' > .bo-out/.gitignore && printf patch > .bo-out/fix.patch`,
	}, release))
	commitInitialFile(h)
	owner := inCodexThread(h, deliveryOwnerSession)
	writer := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--role", "writing", "--task", task)
	if result := cliJSON[testRequest](owner, "wait", writer.RequestID); result.Status != "completed" {
		t.Fatalf("writing request failed: %+v", result)
	}
	tree := findWritingCheckout(t, cliJSON[listedWorktrees](owner, "list"), writer.WorkerID)
	if status := gitInCheckout(h, tree.Path, "status", "--porcelain"); status != "" {
		t.Fatalf("local output changed Git status: %s", status)
	}

	kept := cliJSON[closeWorktreeReceipt](owner, "close", writer.WorkerID)
	if kept.WorktreeRemoved || kept.BranchRemoved || !strings.Contains(kept.WorktreeKept, ".bo-out") {
		t.Fatalf("close with output = %+v", kept)
	}
	output := filepath.Join(tree.Path, ".bo-out")
	if got := readFile(t, filepath.Join(output, "fix.patch")); got != "patch" {
		t.Fatalf("patch after close = %q", got)
	}

	if err := os.Rename(output, filepath.Join(t.TempDir(), "collected")); err != nil {
		t.Fatal(err)
	}
	if retry := cliJSON[closeWorktreeReceipt](owner, "close", writer.WorkerID); !retry.WorktreeRemoved || !retry.BranchRemoved {
		t.Fatalf("close after collection = %+v", retry)
	}
}
