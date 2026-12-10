package integration

import (
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// startOpenCodeRole starts an OpenCode worker of role on task.
func startOpenCodeRole(h *harness, session *mcp.ClientSession, role, task string, extra map[string]any) testReceipt {
	h.t.Helper()
	input := map[string]any{"repository": h.repo, "runtime": "opencode", "task": task}
	if role == "writing" {
		input["role"], input["model"] = "writing", followUpModel
	}
	for key, value := range extra {
		input[key] = value
	}
	return mcpJSON[testReceipt](h, session, "start_worker", input)
}

// cancelOpenCode cancels the worker once its request shows a reply and
// waits until the request ended canceled.
func cancelOpenCode(h *harness, session *mcp.ClientSession, active testReceipt) {
	h.t.Helper()
	mcpJSON[core.CancelResult](h, session, "cancel_worker", map[string]any{"worker_id": active.WorkerID, "no_wip": true})
	if outcome := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": active.RequestID}); outcome.Status != "canceled" {
		h.t.Fatalf("canceled request = %+v", outcome)
	}
}

func waitForPartialReply(h *harness, session *mcp.ClientSession, active testReceipt) {
	h.t.Helper()
	pollUntil(h.t, func() bool {
		return mcpJSON[core.RequestStatus](h, session, "request_status", map[string]any{"request_id": active.RequestID}).Reply != ""
	})
}

// recall sends the fixture's recall task as a follow-up and returns its reply.
func recall(h *harness, session *mcp.ClientSession, workerID string) string {
	h.t.Helper()
	follow := mcpJSON[testReceipt](h, session, "submit_request", map[string]any{"worker_id": workerID, "task": recallTask})
	result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": follow.RequestID})
	if result.Status != "completed" {
		h.t.Fatalf("follow-up = %+v", result)
	}
	return result.Reply
}

func TestOpenCodeFollowUpAfterACancelRunsInTheSameSession(t *testing.T) {
	for _, role := range []string{"read-only", "writing"} {
		t.Run(role, func(t *testing.T) {
			h := newOpenCodeFixture(t)
			commitInitialFile(h)
			session := connectSession(h, "OpenCode cancel")
			active := startOpenCodeRole(h, session, role, "Wait for cancel.", nil)
			waitForPartialReply(h, session, active)

			cancelOpenCode(h, session, active)

			reply := recall(h, session, active.WorkerID)
			if !strings.Contains(reply, `earlier prompts: ["Wait for cancel."]`) || !strings.Contains(reply, "excerpts false") {
				t.Fatalf("follow-up = %q, want it in the process and session of the canceled request", reply)
			}
		})
	}
}

func TestOpenCodeInterruptAndSendContinuesTheSession(t *testing.T) {
	h := newOpenCodeFixture(t)
	session := connectSession(h, "OpenCode interrupt")
	active := startOpenCodeRole(h, session, "read-only", "Wait for cancel.", nil)
	waitForPartialReply(h, session, active)
	listed := mcpJSON[core.WorkerList](h, session, "list_workers", struct{}{}).Workers
	if len(listed) != 1 || listed[0].InterruptUnavailable != "" {
		t.Fatalf("list_workers = %+v, want interrupt & send available", listed)
	}

	interrupting := mcpJSON[interruptReceipt](h, session, "submit_request", map[string]any{
		"worker_id": active.WorkerID, "task": recallTask, "delivery": "interrupt",
	})
	if interrupting.InterruptedRequestID != active.RequestID {
		t.Fatalf("receipt = %+v, want it to interrupt %s", interrupting, active.RequestID)
	}
	if stopped := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": active.RequestID}); stopped.Status != "canceled" {
		t.Fatalf("interrupted request = %+v", stopped)
	}
	result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": interrupting.RequestID})
	if result.Status != "completed" || !strings.Contains(result.Reply, `earlier prompts: ["Wait for cancel."]`) {
		t.Fatalf("interrupting request = %+v, want it in the same session", result)
	}
}

// An OpenCode that does not answer the cancel in time is ended. A read-only
// worker resumes its stored session in a new process; a writer, whose
// private profile went with the process, gets a new session with excerpts.
func TestOpenCodeCancelThatIsNotAnsweredEndsTheProcess(t *testing.T) {
	t.Setenv("BO_TEST_OPENCODE_ECHO", "1")
	t.Setenv("BO_TEST_OPENCODE_RESUME", "known")
	for _, test := range []struct {
		role, want string
	}{
		{"read-only", "resumed="},
		{"writing", "excerpts true"},
	} {
		t.Run(test.role, func(t *testing.T) {
			h := newOpenCodeFixture(t)
			commitInitialFile(h)
			session := connectSession(h, "OpenCode unanswered cancel")
			active := startOpenCodeRole(h, session, test.role, ignoreCancelTask, nil)
			waitForPartialReply(h, session, active)

			cancelOpenCode(h, session, active)

			reply := recall(h, session, active.WorkerID)
			if !strings.Contains(reply, "earlier prompts: []") || !strings.Contains(reply, test.want) {
				t.Fatalf("follow-up = %q, want a new process with %q", reply, test.want)
			}
		})
	}
}

// A stalled session may carry its fault into the follow-up: a cancel of a
// stalled request ends the process, and the follow-up starts a fresh
// session with excerpts, without session/resume, for both roles.
func TestOpenCodeCancelOfAStalledRequestStartsAFreshSession(t *testing.T) {
	t.Setenv("BO_TEST_OPENCODE_ECHO", "1")
	t.Setenv("BO_TEST_OPENCODE_RESUME", "known")
	for _, role := range []string{"read-only", "writing"} {
		t.Run(role, func(t *testing.T) {
			h := newOpenCodeFixture(t)
			commitInitialFile(h)
			session := connectSession(h, "OpenCode stalled cancel")
			active := startOpenCodeRole(h, session, role, silentUntilCancelTask, map[string]any{"stall_after_seconds": 1})
			pollUntil(t, func() bool {
				return mcpJSON[core.RequestStatus](h, session, "request_status", map[string]any{"request_id": active.RequestID}).Stalled != nil
			})

			cancelOpenCode(h, session, active)

			reply := recall(h, session, active.WorkerID)
			if !strings.Contains(reply, "earlier prompts: []") || !strings.Contains(reply, "excerpts true") || strings.Contains(reply, "resumed=") {
				t.Fatalf("follow-up = %q, want a fresh session with excerpts", reply)
			}
		})
	}
}

// An OpenCode that ends its process on a cancel is noticed at the first
// one: the follow-up opens a new session, and interrupt & send is off for
// the worker with what was observed as the reason.
func TestOpenCodeThatEndsItsProcessOnACancelTurnsInterruptOff(t *testing.T) {
	h := newOpenCodeFixture(t)
	session := connectSession(h, "OpenCode exit on cancel")
	active := startOpenCodeRole(h, session, "read-only", exitOnCancelTask, nil)
	waitForPartialReply(h, session, active)

	cancelOpenCode(h, session, active)

	if reply := recall(h, session, active.WorkerID); !strings.Contains(reply, "earlier prompts: []") || !strings.Contains(reply, "excerpts true") {
		t.Fatalf("follow-up = %q, want a new session with excerpts", reply)
	}
	running := mcpJSON[testReceipt](h, session, "submit_request", map[string]any{"worker_id": active.WorkerID, "task": "Wait for cancel."})
	waitForPartialReply(h, session, running)
	listed := mcpJSON[core.WorkerList](h, session, "list_workers", struct{}{}).Workers
	if len(listed) != 1 || !strings.Contains(listed[0].InterruptUnavailable, "ended its process after session/cancel") {
		t.Fatalf("list_workers = %+v, want interrupt & send off with the observation", listed)
	}
	cancelOpenCode(h, session, running)
}
