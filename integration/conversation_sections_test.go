package integration

import (
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestMainConversationSectionsInTwoPTYReaders(t *testing.T) {
	h := newSessionFixture(t)
	useFlatWorkerList(h)
	owner := inCodexThread(h, deliveryOwnerSession)
	request := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", thinkingTask)
	small := openTerminalAt(h, 24, 80)
	large := openTerminalAt(h, 32, 120)
	contains := func(rows, columns int, terminal *terminalOutput, text ...string) {
		t.Helper()
		terminal.expectScreen(t, rows, columns, strings.Join(text, ", "), screenHas(text...))
	}
	contains(24, 80, small, "Prompt", thinkingTask, "History", "Reasoning summary", thinkingFirstLine, "Worker reply · pending")
	contains(32, 120, large, "Reasoning summary", thinkingFirstLine)

	small.typeKeys(t, "\x1b3")
	contains(24, 80, small, "▸ Reasoning summary")
	contains(32, 120, large, "▾ Reasoning summary", thinkingFirstLine)
	releaseThinkingFixture(h, nextThinkingChunk)
	contains(32, 120, large, "▾ Reasoning summary", thinkingLatestLine)
	releaseThinkingFixture(h, finishThinkingTurn)
	contains(24, 80, small, "▸ Reasoning summary", "Worker reply · unread · final", thinkingReply)
	contains(32, 120, large, "▾ Reasoning summary", "Worker reply · unread · final", thinkingReply)

	small.typeKeys(t, "\x1b3")
	contains(24, 80, small, "▾ Reasoning summary", thinkingFirstLine, thinkingLatestLine)
	// A targeted wait offers an acknowledgement only while delivery is pending.
	result := cliJSON[core.CoordinatorRequest](owner, "wait", request.RequestID, "--timeout", "2")
	if result.RequestID != request.RequestID || result.WorkerID != request.WorkerID || result.Status != "completed" ||
		result.ResultRead || result.AckID == "" || result.Reply != thinkingReply {
		t.Fatalf("opening two readers or toggling a section affected the result: %+v", result)
	}
	small.detach(h.context, t)
	large.detach(h.context, t)
}

func TestMainConversationWithOlderServiceAtBothSizes(t *testing.T) {
	binary := preHoldEvidenceBinary(t)
	h := newSessionFixture(t)
	useFlatWorkerList(h)
	shutDown(h)
	older := withBinary(h, binary)
	older.startService()
	cliJSON[testReceipt](older, "start", "--repo", h.repo, "--task", thinkingTask)

	small := openTerminalAt(h, 24, 80)
	large := openTerminalAt(h, 32, 120)
	initial := screenHas(thinkingTask, "Reasoning summary · unavailable", "Thinking · "+thinkingFirstLine)
	small.expectScreen(t, 24, 80, "legacy conversation and pending reply", initial)
	large.expectScreen(t, 32, 120, "legacy conversation and recorded start time", func(screen string) bool {
		return initial(screen) && strings.Contains(screen, "started ·")
	})
	releaseThinkingFixture(h, nextThinkingChunk)
	releaseThinkingFixture(h, finishThinkingTurn)
	final := screenHas("Reasoning summary · unavailable", "Worker reply · unread · final", thinkingReply)
	small.expectScreen(t, 24, 80, "legacy final reply", final)
	large.expectScreen(t, 32, 120, "legacy final reply", final)
	small.detach(h.context, t)
	large.detach(h.context, t)
	shutDown(older)
}
