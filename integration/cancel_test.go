package integration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	cancelTask              = "Write a partial change and then keep working."
	inspectTask             = "Explain the change you made before I canceled."
	userCanceledTask        = "Queued user question."
	coordinatorCanceledTask = "Queued coordinating agent question."
	independentTask         = "Keep going independently."
	independentReply        = "The other worker completed."
	inspectReply            = "I found the partial change in shared.txt."
)

func TestCancelSelectedWorkerAndInspectPartialWorkFromTUI(t *testing.T) {
	releaseOther := make(chan struct{})
	h := newHarness(t, cancelModel(releaseOther))
	commitInitialFile(h)
	gitInCheckout(h, h.repo, "config", "user.name", "Fixture")
	gitInCheckout(h, h.repo, "config", "user.email", "fixture@example.invalid")

	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", cancelTask)
	second := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", independentTask)
	tree := waitForWritingCheckout(h, first.WorkerID)
	useFlatWorkerList(h)
	terminal := openTerminal(h)
	terminal.expect(h.context, t, cancelTask)
	partialFile := filepath.Join(tree.Path, "shared.txt")
	pidFile := filepath.Join(tree.Path, "writer.pid")
	pollUntil(t, func() bool {
		partial, _ := os.ReadFile(partialFile)
		pid, _ := os.ReadFile(pidFile)
		return string(partial) == "partial" && len(pid) > 0
	})
	pid, err := strconv.Atoi(readFile(t, pidFile))
	if err != nil {
		t.Fatal(err)
	}

	terminal.typeKeys(t, userCanceledTask+"\r")
	terminal.expect(h.context, t, "User · queued")
	session := connectMCP(h)
	queued := mcpJSON[testReceipt](h, session, "submit_request", map[string]any{
		"worker_id": first.WorkerID, "task": coordinatorCanceledTask,
	})
	terminal.expect(h.context, t, coordinatorCanceledTask)

	canceled := len(terminal.contents())
	// Ctrl+K asks first; only Enter cancels.
	terminal.typeKeys(t, "\x0b")
	terminal.expectAfter(h.context, t, canceled, "Confirm cancel")
	terminal.typeKeys(t, "\r"+inspectTask+"\r")
	ctx, stop := context.WithTimeout(h.context, eventDeadline)
	defer stop()
	terminal.expectAfter(ctx, t, canceled, "User · canceled")
	terminal.expectAfter(ctx, t, canceled, "Coordinating agent · canceled")
	terminal.expectAfter(h.context, t, canceled, "WIP commit")
	active := cliJSON[testRequest](h, "wait", first.RequestID)
	queuedResult := mcpJSON[testRequest](h, session, "wait_for_reply", map[string]any{"request_id": queued.RequestID})
	if active.Status != "canceled" || queuedResult.Status != "canceled" || queuedResult.Reply != "" {
		t.Fatalf("active request = %+v, queued request = %+v", active, queuedResult)
	}
	pollUntil(t, func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) })

	terminal.expect(h.context, t, inspectReply)
	if partial := readFile(t, partialFile); partial != "partial" {
		t.Fatalf("retained file = %q, want partial", partial)
	}
	if retained := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), first.WorkerID); retained != tree {
		t.Fatalf("cancellation changed worktree identity: %+v vs %+v", retained, tree)
	}

	close(releaseOther)
	if result := cliJSON[testRequest](h, "wait", second.RequestID); result.Status != "completed" || result.Reply != independentReply {
		t.Fatalf("other worker request = %+v", result)
	}
}

type cancelReceipt struct {
	WorkerID string   `json:"worker_id"`
	Requests []string `json:"canceled_request_ids"`
	Named    []struct {
		RequestID string `json:"request_id"`
		Kind      string `json:"kind"`
		StartedBy string `json:"started_by"`
	} `json:"canceled_requests"`
	WIP     string `json:"wip_commit"`
	Message string `json:"wip_message"`
}

func TestCancelWriterWIPAcrossCLIAndMCP(t *testing.T) {
	h := newSessionFixture(t)
	base := commitInitialFile(h)
	gitInCheckout(h, h.repo, "config", "user.name", "Fixture")
	gitInCheckout(h, h.repo, "config", "user.email", "fixture@example.invalid")
	session := connectMCP(h)

	for _, option := range []string{"CLI default", "CLI --no-wip", "MCP no_wip", "--commit never"} {
		t.Run(option, func(t *testing.T) {
			args := []string{"start", "--repo", h.repo, "--role", "writing", "--task", missingAckTask}
			if option == "--commit never" {
				args = append(args, "--commit", "never")
			}
			first := cliJSON[testReceipt](h, args...)
			tree := waitForWritingCheckout(h, first.WorkerID)
			pollUntil(t, func() bool {
				return cliJSON[testRequest](h, "status", first.RequestID).Reply == partialReply
			})
			if err := os.WriteFile(filepath.Join(tree.Path, "wip.txt"), []byte("partial"), 0600); err != nil {
				t.Fatal(err)
			}

			var result cancelReceipt
			switch option {
			case "CLI --no-wip":
				result = cliJSON[cancelReceipt](h, "cancel", first.WorkerID, "--no-wip")
			case "MCP no_wip":
				result = mcpJSON[cancelReceipt](h, session, "cancel_worker", map[string]any{"worker_id": first.WorkerID, "no_wip": true})
			default:
				result = cliJSON[cancelReceipt](h, "cancel", first.WorkerID)
			}
			type wipStatus struct {
				testRequest
				WIP string `json:"wip_commit"`
			}
			status := cliJSON[wipStatus](h, "wait", first.RequestID)
			head := gitInCheckout(h, tree.Path, "rev-parse", "HEAD")
			if option == "CLI default" {
				if head == base || result.WIP != head || status.WIP != head {
					t.Fatalf("cancel = %+v, status WIP = %q, HEAD = %s (base %s)", result, status.WIP, head, base)
				}
			} else if head != base || result.WIP != "" || status.WIP != "" || gitInCheckout(h, tree.Path, "status", "--porcelain") != "?? wip.txt" {
				t.Fatalf("cancel = %+v, status WIP = %q, HEAD = %s (base %s), want uncommitted changes", result, status.WIP, head, base)
			}
			// The older field stays; the new one names the same request.
			if len(result.Named) != 1 || result.Named[0].RequestID != first.RequestID || result.Named[0].Kind != "task" ||
				result.Named[0].StartedBy != "coordinating agent" || !slices.Equal(result.Requests, []string{first.RequestID}) {
				t.Fatalf("cancel answer = %+v, want canceled_request_ids and canceled_requests naming the task", result)
			}
		})
	}
}

func TestCancelStartingWorkerFromCLI(t *testing.T) {
	const initialTask = "This request never reaches Codex."
	const followUp = "Start after cancellation."
	wrapperDir := t.TempDir()
	launched := filepath.Join(wrapperDir, "first-launch")
	realCodex := harnessCodexBinary(t)
	wrapper := filepath.Join(wrapperDir, "codex")
	script := "#!/bin/sh\nif mkdir " + shellPath(launched) + "; then\n" +
		"  while :; do sleep 0.1; done\nfi\nexec " + shellPath(realCodex) + " \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_TEST_CODEX", wrapper)

	h := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		messages, err := modelUserMessages(r)
		if err != nil || len(messages) == 0 {
			http.Error(w, "expected an active request", http.StatusBadRequest)
			return
		}

		task := messages[len(messages)-1]
		if slices.Contains(messages, initialTask) {
			task = "Unexpected original request in Codex conversation."
		}
		conversationReply(w, "started", task)
	}))
	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", initialTask)
	pollUntil(t, func() bool {
		_, err := os.Stat(launched)
		return err == nil
	})

	result := cliJSON[cancelReceipt](h, "cancel", first.WorkerID)
	if result.WorkerID != first.WorkerID || len(result.Requests) != 1 || result.Requests[0] != first.RequestID {
		t.Fatalf("cancel result = %+v, want original request %+v", result, first)
	}
	next := cliJSON[testReceipt](h, "submit", "--worker", first.WorkerID, "--task", followUp)

	pollUntil(t, func() bool { return cliJSON[testRequest](h, "status", first.RequestID).Status == "canceled" })
	if next.WorkerID != first.WorkerID {
		t.Fatalf("follow-up was routed to a different worker: %+v", next)
	}
	if result := cliJSON[testRequest](h, "wait", next.RequestID); result.Status != "completed" || result.Reply != followUp {
		t.Fatalf("follow-up after bootstrap cancellation = %+v", result)
	}
}

func TestCancelAwaitingApprovalFromMCP(t *testing.T) {
	const approvalTask = "Request approval for a write."
	const followUp = "Continue after I canceled the pending approval."
	h := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		messages, err := modelUserMessages(r)
		if err != nil || len(messages) == 0 {
			http.Error(w, "expected an active request", http.StatusBadRequest)
			return
		}

		if messages[len(messages)-1] == approvalTask {
			cancelCommand(w, "approval-to-cancel", `{"cmd":"printf unexpected > approval.txt","justification":"Record the approved write","sandbox_permissions":"require_escalated","login":false}`)
			return
		}

		if !slices.Contains(messages, approvalTask) {
			conversationReply(w, "missing-approval", "The approval request is missing from my conversation.")
			return
		}

		conversationReply(w, "after-cancel", followUp)
	}))
	commitInitialFile(h)
	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--ask-approvals", "--task", approvalTask)
	tree := waitForWritingCheckout(h, first.WorkerID)
	type requestWithApprovals struct {
		testRequest
		Approvals []observedApproval
	}
	waitForPendingApproval(h, first.RequestID, 1)

	session := connectMCP(h)
	canceled := mcpJSON[cancelReceipt](h, session, "cancel_worker", map[string]any{"worker_id": first.WorkerID})
	if canceled.WorkerID != first.WorkerID || len(canceled.Requests) != 1 || canceled.Requests[0] != first.RequestID {
		t.Fatalf("MCP cancel result = %+v, want original request %+v", canceled, first)
	}
	next := mcpJSON[testReceipt](h, session, "submit_request", map[string]any{"worker_id": first.WorkerID, "task": followUp})

	previous := cliJSON[requestWithApprovals](h, "wait", first.RequestID)
	if previous.Status != "canceled" || len(previous.Approvals) != 1 || previous.Approvals[0].State != "canceled" {
		t.Fatalf("pending approval did not cancel: %+v", previous)
	}
	if result := cliJSON[testRequest](h, "wait", next.RequestID); result.Status != "completed" || result.Reply != followUp {
		t.Fatalf("follow-up after approval cancellation = %+v", result)
	}
	if _, err := os.Stat(filepath.Join(tree.Path, "approval.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("canceled command created approval.txt or stat failed: %v", err)
	}
}

// eventDeadline is how long a test waits for something that must happen: a
// reply, a screen, a process start. The wait polls with a short tick and ends
// at once on success, so the long bound costs nothing on a quiet machine and
// keeps a loaded one (other sessions' simulators) from failing a test that
// passes alone.
const eventDeadline = 60 * time.Second

// pollUntil polls condition every 25 ms until it holds or eventDeadline ends.
func pollUntil(t *testing.T, condition func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), eventDeadline)
	defer cancel()
	pollUntilContext(t, ctx, condition)
}

func pollUntilContext(t *testing.T, ctx context.Context, condition func() bool) {
	t.Helper()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for !condition() {
		select {
		case <-ctx.Done():
			t.Fatal("condition did not become true before the deadline")
		case <-ticker.C:
		}
	}
}

func cancelModel(releaseOther <-chan struct{}) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Input []struct {
				Type, Role string
				CallID     string `json:"call_id"`
				Output     string
				Content    []struct{ Text string }
			}
		}

		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		var task string
		hasPriorTask, readPartial := false, false
		for _, item := range payload.Input {
			if item.Type == "message" && item.Role == "user" && len(item.Content) == 1 {
				task = taskWithoutRevision(item.Content[0].Text)
				hasPriorTask = hasPriorTask || task == cancelTask
			}
			if item.Type == "function_call_output" && item.CallID == "inspect-partial" {
				readPartial = strings.Contains(item.Output, "partial")
			}
		}

		switch task {
		case cancelTask:
			cancelCommand(w, "write-until-cancel", `{"cmd":"printf partial > shared.txt; printf %s $$ > writer.pid; sleep 600; printf finished > shared.txt","login":false,"yield_time_ms":10000}`)
		case inspectTask:
			switch {
			case !hasPriorTask:
				conversationReply(w, "missing-context", "The original request is missing from my conversation.")
			case readPartial:
				conversationReply(w, "inspected", inspectReply)
			default:
				cancelCommand(w, "inspect-partial", `{"cmd":"cat shared.txt","login":false}`)
			}
		case independentTask:
			select {
			case <-releaseOther:
				conversationReply(w, "independent", independentReply)
			case <-r.Context().Done():
			}
		default:
			conversationReply(w, "unexpected", "Unexpected task: "+task)
		}
	}
}

func cancelCommand(w http.ResponseWriter, id, arguments string) {
	writeResponse(w, "response-"+id, map[string]any{
		"id": "function-" + id, "type": "function_call", "name": "exec_command",
		"call_id": id, "arguments": arguments,
	})
}
