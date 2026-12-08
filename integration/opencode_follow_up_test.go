package integration

import (
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const followUpModel = "opencode-go/minimax-m4"

// startWritingOpenCode starts a writing OpenCode worker with an explicit model.
func startWritingOpenCode(h *harness, session *mcp.ClientSession, task string) testReceipt {
	return mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
		"repository": h.repo, "runtime": "opencode", "role": "writing", "model": followUpModel, "task": task,
	})
}

// requireWorkersModel fails unless the request ran on the worker's own model.
// The fixture's sessions come up on another model, so a follow-up that did not
// select the worker's model would report that one.
func requireWorkersModel(t *testing.T, h *harness, session *mcp.ClientSession, request testReceipt) {
	t.Helper()

	status := mcpJSON[core.RequestStatus](h, session, "request_status", map[string]any{"request_id": request.RequestID})
	if status.Status != "completed" || status.Provider != "opencode-go" || status.EffectiveModel != "minimax-m4" {
		t.Fatalf("the follow-up did not run on %s: %+v", followUpModel, status)
	}
}

func TestOpenCodeWritingFollowUpAfterACanceledTurnRunsOnTheWorkersModel(t *testing.T) {
	h := newOpenCodeFixture(t)
	commitInitialFile(h)
	session := connectSession(h, "OpenCode follow-up")

	active := startWritingOpenCode(h, session, "Wait for cancel.")
	pollUntil(t, func() bool {
		return mcpJSON[core.RequestStatus](h, session, "request_status", map[string]any{"request_id": active.RequestID}).Reply != ""
	})
	mcpJSON[core.CancelResult](h, session, "cancel_worker", map[string]any{"worker_id": active.WorkerID})
	if outcome := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": active.RequestID}); outcome.Status != "canceled" {
		t.Fatalf("canceled request = %+v", outcome)
	}

	// The follow-up names the worker's own model, as the coordinator did.
	follow := mcpJSON[testReceipt](h, session, "submit_request", map[string]any{
		"worker_id": active.WorkerID, "task": "Continue.", "model": followUpModel,
	})
	result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": follow.RequestID})
	if result.Status != "completed" || !strings.Contains(result.Reply, "Continue.") {
		t.Fatalf("follow-up = %+v", result)
	}

	requireWorkersModel(t, h, session, follow)
}

func TestOpenCodeWritingFollowUpAfterACompletedTurnRunsOnTheWorkersModel(t *testing.T) {
	h := newOpenCodeFixture(t)
	commitInitialFile(h)
	session := connectSession(h, "OpenCode follow-up")

	first := startWritingOpenCode(h, session, "First request.")
	if result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": first.RequestID}); result.Status != "completed" {
		t.Fatalf("first request = %+v", result)
	}

	follow := mcpJSON[testReceipt](h, session, "submit_request", map[string]any{"worker_id": first.WorkerID, "task": "Continue."})
	if result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": follow.RequestID}); result.Status != "completed" {
		t.Fatalf("follow-up = %+v", result)
	}

	requireWorkersModel(t, h, session, follow)
}

func TestOpenCodeFollowUpRejectsAnotherModel(t *testing.T) {
	h := newOpenCodeFixture(t)
	commitInitialFile(h)
	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing",
		"--model", followUpModel, "--task", "First request.")
	if result := cliJSON[core.Request](h, "wait", first.RequestID); result.Status != "completed" {
		t.Fatalf("first request = %+v", result)
	}

	for _, flag := range [][]string{{"--model", "opencode-go/glm-5.3"}, {"--effort", "high"}} {
		output, err := h.command(append([]string{"submit", "--worker", first.WorkerID, "--task", "Continue."}, flag...)...).CombinedOutput()
		if err == nil || !strings.Contains(string(output), "model changes on follow-up requests are unavailable for OpenCode") {
			t.Errorf("%v: output = %q, err = %v", flag, output, err)
		}
	}
}
