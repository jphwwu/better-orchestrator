package integration

import (
	"testing"
)

type testRequestCost struct {
	State   string           `json:"state"`
	Tokens  *testTokenCounts `json:"tokens"`
	Summary string           `json:"summary"`
}

type requestWithCost struct {
	Cost *testRequestCost `json:"cost"`
}

func costFromStatus(h *harness, requestID string) *testRequestCost {
	return cliJSON[requestWithCost](h, "status", requestID).Cost
}

func requireRequestCost(t *testing.T, cost *testRequestCost, state string, total int64) {
	t.Helper()
	if cost == nil || cost.State != state || cost.Tokens == nil || cost.Tokens.TotalTokens != total {
		t.Fatalf("cost = %+v (tokens %+v), want %s with %d tokens", cost, cost.Tokens, state, total)
	}
}

func TestEachCodexRequestShowsItsOwnTokensNotTheWorkersTotal(t *testing.T) {
	h := newSessionFixture(t)
	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", usageTask)
	if result := cliJSON[testRequest](h, "wait", first.RequestID); result.Status != "completed" {
		t.Fatalf("first request = %+v", result)
	}
	second := cliJSON[testReceipt](h, "submit", "--worker", first.WorkerID, "--task", usageTask)
	if result := cliJSON[testRequest](h, "wait", second.RequestID); result.Status != "completed" {
		t.Fatalf("second request = %+v", result)
	}

	for _, id := range []string{first.RequestID, second.RequestID} {
		cost := costFromStatus(h, id)
		requireRequestCost(t, cost, "measured", 200)
		if cost.Tokens.InputTokens != 160 || cost.Tokens.CachedInputTokens != 70 || cost.Tokens.OutputTokens != 40 {
			t.Fatalf("request %s tokens = %+v, want its own 160 in (70 cached) and 40 out", id, cost.Tokens)
		}
	}
	// The worker's session total stays what it was.
	requireWorkerUsageTotal(t, workerUsageFromStatus(h, second.RequestID), 400)
}

func TestCodexTokensThatArriveAfterTheTurnEndedStayWithTheirRequestAcrossARestart(t *testing.T) {
	h := newSessionFixture(t)
	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", lateUsageTask)
	if result := cliJSON[testRequest](h, "wait", worker.RequestID); result.Status != "completed" {
		t.Fatalf("turn result = %+v", result)
	}

	pollUntil(t, func() bool {
		cost := costFromStatus(h, worker.RequestID)
		return cost != nil && cost.State == "measured" && cost.Tokens != nil && cost.Tokens.TotalTokens == 200
	})

	h.crash()
	h.startService()
	requireRequestCost(t, costFromStatus(h, worker.RequestID), "measured", 200)
}

func TestCanceledAndFailedCodexRequestsAreNotMeasuredAndNeverZero(t *testing.T) {
	h := newSessionFixture(t)
	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", usageTask)
	if result := cliJSON[testRequest](h, "wait", worker.RequestID); result.Status != "completed" {
		t.Fatalf("turn result = %+v", result)
	}

	failed := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", failedUsageTask)
	if result := cliJSON[testRequest](h, "wait", failed.RequestID); result.Status != "failed" {
		t.Fatalf("failed turn = %+v", result)
	}
	requireRequestCost(t, costFromStatus(h, failed.RequestID), "partial", 200)

	canceled := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", canceledUsageTask)
	pollUntil(t, func() bool {
		cost := costFromStatus(h, canceled.RequestID)
		return cost != nil && cost.Tokens != nil && cost.Tokens.TotalTokens == 200
	})
	cliJSON[cancelReceipt](h, "cancel", worker.WorkerID)
	if result := cliJSON[testRequest](h, "wait", canceled.RequestID); result.Status != "canceled" {
		t.Fatalf("canceled turn = %+v", result)
	}
	requireRequestCost(t, costFromStatus(h, canceled.RequestID), "partial", 200)

	h.crash()
	h.startService()
	requireRequestCost(t, costFromStatus(h, canceled.RequestID), "partial", 200)
	requireRequestCost(t, costFromStatus(h, failed.RequestID), "partial", 200)
}
