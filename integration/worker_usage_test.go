package integration

import (
	"net/http"
	"os"
	"testing"
)

const (
	usageTask         = "Report worker token usage."
	failedUsageTask   = "Fail after reporting usage."
	canceledUsageTask = "Wait for cancellation after reporting usage."
	reroutedUsageTask = "Report a rerouted model."
	lateUsageTask     = "Send usage after the turn completes."
)

func TestLateUsageIsRecordedWhileWorkerIsIdle(t *testing.T) {
	h := newSessionFixture(t)
	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", lateUsageTask)
	if result := cliJSON[testRequest](h, "wait", worker.RequestID); result.Status != "completed" {
		t.Fatalf("turn result = %+v", result)
	}

	pollUntil(t, func() bool {
		usage := workerUsageFromStatus(h, worker.RequestID)
		return usage != nil && usage.Total.TotalTokens == 200
	})
	if err := h.service.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if err := h.service.Wait(); err != nil {
		t.Fatal(err)
	}
	h.startService()
	requireWorkerUsageTotal(t, workerUsageFromStatus(h, worker.RequestID), 200)
}

type testTokenCounts struct {
	TotalTokens           int64 `json:"total_tokens"`
	InputTokens           int64 `json:"input_tokens"`
	CachedInputTokens     int64 `json:"cached_input_tokens"`
	CacheWriteInputTokens int64 `json:"cache_write_input_tokens"`
	OutputTokens          int64 `json:"output_tokens"`
	ReasoningOutputTokens int64 `json:"reasoning_output_tokens"`
}

type testWorkerUsage struct {
	Latest         *testTokenCounts `json:"latest"`
	Total          testTokenCounts  `json:"total"`
	ContextWindow  int64            `json:"context_window"`
	ContextPercent *float64         `json:"context_percent"`
	RequestedModel string           `json:"requested_model"`
	EffectiveModel string           `json:"effective_model"`
}

type workerWithUsage struct {
	ID    string           `json:"id"`
	Usage *testWorkerUsage `json:"usage"`
}

type workersWithUsage struct {
	Workers []workerWithUsage `json:"workers"`
}

func TestWorkerUsageIsVisibleThroughCLIAndMCP(t *testing.T) {
	h := newSessionFixture(t)
	session := connectMCP(h)
	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", usageTask)
	if result := cliJSON[testRequest](h, "wait", worker.RequestID); result.Status != "completed" {
		t.Fatalf("turn result = %+v", result)
	}

	lists := []workersWithUsage{
		cliJSON[workersWithUsage](h, "list"),
		mcpJSON[workersWithUsage](h, session, "list_workers", map[string]any{}),
	}
	views := []workerWithUsage{
		cliJSON[workerWithUsage](h, "status", worker.RequestID),
		mcpJSON[workerWithUsage](h, session, "request_status", map[string]any{"request_id": worker.RequestID}),
	}
	for _, list := range lists {
		if len(list.Workers) != 1 || list.Workers[0].ID != worker.WorkerID {
			t.Fatalf("unexpected workers: %+v", list.Workers)
		}

		views = append(views, list.Workers[0])
	}

	want := testTokenCounts{
		TotalTokens: 200, InputTokens: 160, CachedInputTokens: 70,
		CacheWriteInputTokens: 15, OutputTokens: 40, ReasoningOutputTokens: 12,
	}
	for _, view := range views {
		if view.Usage == nil || view.Usage.Latest == nil || *view.Usage.Latest != want || view.Usage.Total != want {
			t.Fatalf("usage = %+v, want latest and total %+v", view.Usage, want)
		}

		if view.Usage.ContextWindow != 1000 || view.Usage.ContextPercent == nil || *view.Usage.ContextPercent != 20 {
			t.Fatalf("usage = %+v, want 20%% of 1000 context tokens", view.Usage)
		}
	}
}

func TestWorkerUsageIgnoresDuplicatesAndSurvivesCancellationAndRestart(t *testing.T) {
	h := newSessionFixture(t)
	// Only the owning conversation may cancel the worker.
	h = inClaudeConversation(h, deliveryOwnerSession)
	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", usageTask)
	if result := cliJSON[testRequest](h, "wait", worker.RequestID); result.Status != "completed" {
		t.Fatalf("turn result = %+v", result)
	}

	failed := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", failedUsageTask)
	if result := cliJSON[testRequest](h, "wait", failed.RequestID); result.Status != "failed" {
		t.Fatalf("failed turn = %+v", result)
	}
	requireWorkerUsageTotal(t, workerUsageFromStatus(h, failed.RequestID), 400)

	canceled := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", canceledUsageTask)
	pollUntil(t, func() bool {
		usage := workerUsageFromStatus(h, canceled.RequestID)
		return usage != nil && usage.Total.TotalTokens == 600
	})
	cliJSON[cancelReceipt](h, "cancel", worker.WorkerID)
	if result := cliJSON[testRequest](h, "wait", canceled.RequestID); result.Status != "canceled" {
		t.Fatalf("canceled turn = %+v", result)
	}
	requireWorkerUsageTotal(t, workerUsageFromStatus(h, canceled.RequestID), 600)

	h.crash()
	h.startService()
	requireWorkerUsageTotal(t, workerUsageFromStatus(h, canceled.RequestID), 600)

	followUp := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", usageTask)
	if result := cliJSON[testRequest](h, "wait", followUp.RequestID); result.Status != "completed" {
		t.Fatalf("turn after restart = %+v", result)
	}
	requireWorkerUsageTotal(t, workerUsageFromStatus(h, followUp.RequestID), 800)
}

func TestWorkerUsageReportsTheRequestedAndEffectiveModel(t *testing.T) {
	h := newSessionFixture(t)
	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", reroutedUsageTask)
	if result := cliJSON[testRequest](h, "wait", worker.RequestID); result.Status != "completed" {
		t.Fatalf("turn result = %+v", result)
	}

	usage := workerUsageFromStatus(h, worker.RequestID)
	if usage == nil || usage.RequestedModel != "fixture-model" || usage.EffectiveModel != "rerouted-model" {
		t.Fatalf("usage = %+v, want both requested and rerouted models", usage)
	}

	followUp := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", usageTask)
	if result := cliJSON[testRequest](h, "wait", followUp.RequestID); result.Status != "completed" {
		t.Fatalf("turn result = %+v", result)
	}
	usage = workerUsageFromStatus(h, followUp.RequestID)
	if usage == nil || usage.RequestedModel != "fixture-model" || usage.EffectiveModel != "fixture-model" {
		t.Fatalf("usage = %+v, want effective model reset at the next turn", usage)
	}
}

func workerUsageFromStatus(h *harness, requestID string) *testWorkerUsage {
	return cliJSON[workerWithUsage](h, "status", requestID).Usage
}

func requireWorkerUsageTotal(t *testing.T, usage *testWorkerUsage, total int64) {
	t.Helper()

	if usage == nil || usage.Total.TotalTokens != total || usage.Latest == nil || usage.Latest.TotalTokens != 200 {
		t.Fatalf("usage = %+v, want latest 200 and total %d", usage, total)
	}

	if usage.ContextWindow != 1000 || usage.ContextPercent == nil || *usage.ContextPercent != 20 {
		t.Fatalf("usage = %+v, want 20%% of 1000 context tokens", usage)
	}
}

func TestWorkerUsageReceivesTokenCountsFromCodexAppServer(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}

		message := map[string]any{
			"id": "usage-reply", "type": "message", "role": "assistant", "status": "completed",
			"content": []map[string]any{{"type": "output_text", "text": "Usage ready.", "annotations": []any{}}},
		}
		writeResponseWithUsage(w, "usage-response", message, map[string]any{
			"input_tokens": 170, "input_tokens_details": map[string]any{"cached_tokens": 64},
			"output_tokens": 40, "output_tokens_details": map[string]any{"reasoning_tokens": 10},
			"total_tokens": 210,
		})
	}))
	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", usageTask)
	if result := cliJSON[testRequest](h, "wait", worker.RequestID); result.Status != "completed" || result.Reply != "Usage ready." {
		t.Fatalf("turn result = %+v", result)
	}

	want := testTokenCounts{TotalTokens: 210, InputTokens: 170, CachedInputTokens: 64, OutputTokens: 40, ReasoningOutputTokens: 10}
	usage := workerUsageFromStatus(h, worker.RequestID)
	if usage == nil || usage.Latest == nil || *usage.Latest != want || usage.Total != want {
		t.Fatalf("token usage = %+v, want latest and total %+v", usage, want)
	}
}
