package integration

import "testing"

const (
	openCodeUsageTask = "Report OpenCode token usage."
	nextUsageUpdate   = "next-usage-update"
	finishUsageTurn   = "finish-usage-turn"
)

type openCodeUsage struct {
	testRequest
	Usage *struct {
		Latest *struct {
			TotalTokens int64 `json:"total_tokens"`
		} `json:"latest"`
		Total struct {
			TotalTokens       int64 `json:"total_tokens"`
			InputTokens       int64 `json:"input_tokens"`
			CachedInputTokens int64 `json:"cached_input_tokens"`
			OutputTokens      int64 `json:"output_tokens"`
		} `json:"total"`
		ContextWindow     int64 `json:"context_window"`
		TokensNotReported bool  `json:"tokens_not_reported"`
	} `json:"usage"`
}

func TestOpenCodeRecordsTheTokenUsageACPReports(t *testing.T) {
	h := newOpenCodeFixture(t)
	useFlatWorkerList(h)
	reported := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--repo", h.repo, "--task", openCodeUsageTask)
	requireLiveUsage := func(tokens int64) {
		t.Helper()
		pollUntil(t, func() bool {
			status := cliJSON[openCodeUsage](h, "status", reported.RequestID)
			usage := status.Usage
			return status.Status == "working" && usage != nil && !usage.TokensNotReported &&
				usage.Latest != nil && usage.Latest.TotalTokens == tokens && usage.Total.TotalTokens == 0
		})
	}

	requireLiveUsage(5300)
	terminal := openTerminalAt(h, 35, 150)
	terminal.expectConversation(h.context, t, h.repo)
	checkpoint := len(terminal.contents())
	terminal.typeKeys(t, "\x0c") // Ctrl+L opens the Inbox table.
	terminal.expectAfter(h.context, t, checkpoint, "CONTEXT")
	terminal.expectAfter(h.context, t, checkpoint, "3%")

	checkpoint = len(terminal.contents())
	releaseThinkingFixture(h, nextUsageUpdate)
	requireLiveUsage(10000)
	terminal.expectAfter(h.context, t, checkpoint, "5%")
	workers := mcpJSON[workersWithUsage](h, connectMCP(h), "list_workers", map[string]any{})
	if len(workers.Workers) != 1 || workers.Workers[0].Usage == nil || workers.Workers[0].Usage.Latest == nil ||
		workers.Workers[0].Usage.Latest.TotalTokens != 10000 {
		t.Fatalf("list_workers = %+v, want the latest live context", workers)
	}

	releaseThinkingFixture(h, finishUsageTurn)
	silent := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--repo", h.repo, "--task", "Review.")
	for _, receipt := range []testReceipt{reported, silent} {
		if result := cliJSON[testRequest](h, "wait", receipt.RequestID); result.Status != "completed" {
			t.Fatalf("OpenCode request = %+v", result)
		}
	}

	usage := cliJSON[openCodeUsage](h, "status", reported.RequestID).Usage
	if usage == nil || usage.TokensNotReported || usage.Total.TotalTokens != 12000 || usage.Total.InputTokens != 11000 ||
		usage.Total.CachedInputTokens != 1500 || usage.Total.OutputTokens != 1000 || usage.Latest == nil ||
		usage.Latest.TotalTokens != 10000 || usage.ContextWindow != 200000 {
		t.Fatalf("usage of the reporting worker = %+v", usage)
	}

	// An OpenCode that reports no tokens does not show a usage of 0.
	if usage := cliJSON[openCodeUsage](h, "status", silent.RequestID).Usage; usage == nil || !usage.TokensNotReported {
		t.Fatalf("usage of the silent worker = %+v, want tokens_not_reported", usage)
	}
}
