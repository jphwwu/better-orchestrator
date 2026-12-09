package integration

import (
	"testing"
	"time"
)

func TestWorkerElapsedTimeIncludesThreadStartup(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_TEST_WITHHOLD_THREAD_START", "1")
	h := newSessionFixture(t)
	// Only the owning conversation may cancel the worker.
	h = inClaudeConversation(h, deliveryOwnerSession)
	active := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", independent)
	status := cliJSON[struct {
		testRequest
		StartedAt time.Time `json:"started_at"`
	}](h, "status", active.RequestID)
	if status.Status != "working" || status.StartedAt.IsZero() {
		t.Fatalf("thread startup should already count as active time: %+v", status)
	}

	cliJSON[cancelReceipt](h, "cancel", active.WorkerID)
	if result := cliJSON[testRequest](h, "wait", active.RequestID); result.Status != "canceled" {
		t.Fatalf("request result = %+v", result)
	}
}

func TestWorkerElapsedTimeStartsWithItsTurn(t *testing.T) {
	type timedRequest struct {
		testRequest
		StartedAt time.Time `json:"started_at"`
	}

	h := newSessionFixture(t)
	// Only the owning conversation may cancel the worker.
	h = inClaudeConversation(h, deliveryOwnerSession)
	active := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", canceledUsageTask)
	pollUntil(t, func() bool {
		usage := workerUsageFromStatus(h, active.RequestID)
		return usage != nil && usage.Total.TotalTokens == 200
	})

	status := cliJSON[timedRequest](h, "status", active.RequestID)
	if status.StartedAt.IsZero() {
		t.Fatal("the running request has no start time")
	}

	queued := cliJSON[testReceipt](h, "submit", "--worker", active.WorkerID, "--task", usageTask)
	status = cliJSON[timedRequest](h, "status", queued.RequestID)
	if status.Status != "queued" || !status.StartedAt.IsZero() {
		t.Fatalf("queued request took a start time before its turn: %+v", status)
	}

	terminal := openTerminalAt(h, 24, 50)
	terminal.expectConversation(h.context, t, h.repo)
	terminal.typeKeys(t, "\x05") // Ctrl+E opens the details behind the one-line header.
	terminal.expect(h.context, t, "Elapsed ")
	terminal.expect(h.context, t, "Context 20%")

	cliJSON[cancelReceipt](h, "cancel", active.WorkerID)
	if result := cliJSON[testRequest](h, "wait", active.RequestID); result.Status != "canceled" {
		t.Fatalf("active request result = %+v", result)
	}
}
