package opencode

import (
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// OpenCode 2.4.6 sends usage_update with the last model call's context use
// before it answers session/prompt, and the answer carries the turn's tokens.
const (
	usageUpdate   = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-1","update":{"sessionUpdate":"usage_update","used":5300,"size":200000,"cost":{"amount":0.01,"currency":"USD"}}}}`
	endTurnTokens = `{"jsonrpc":"2.0","id":1,"result":{"stopReason":"end_turn","usage":{"inputTokens":9000,"outputTokens":700,"totalTokens":12000,"thoughtTokens":300,"cachedReadTokens":1500,"cachedWriteTokens":500}}}`
)

func TestOpenCodeRecordsTheTokenUsageItReports(t *testing.T) {
	var updates []worker.UsageUpdate
	_, _, err := runScriptedPrompt(t, func(s *Session) {
		s.ObserveUsage = func(update worker.UsageUpdate) { updates = append(updates, update) }
	}, replyChunk, usageUpdate, endTurnTokens)
	if err != nil {
		t.Fatal(err)
	}

	// Input includes the cache and output the reasoning, as Codex counts them.
	turn := worker.TokenCounts{TotalTokens: 12000, InputTokens: 11000, CachedInputTokens: 1500, CacheWriteInputTokens: 500,
		OutputTokens: 1000, ReasoningOutputTokens: 300}
	if len(updates) != 1 {
		t.Fatalf("usage updates = %+v, want one for the turn", updates)
	}
	update := updates[0]
	if update.Increase != turn || update.Latest == nil || update.Latest.TotalTokens != 5300 || update.ContextWindow != 200000 {
		t.Fatalf("usage update = %+v (latest %+v), want the turn's tokens and the context use", update, update.Latest)
	}
}

func TestOpenCodeWithoutUsageReportsNoTokens(t *testing.T) {
	var updates []worker.UsageUpdate
	_, _, err := runScriptedPrompt(t, func(s *Session) {
		s.ObserveUsage = func(update worker.UsageUpdate) { updates = append(updates, update) }
	}, replyChunk, endTurn)
	if err != nil {
		t.Fatal(err)
	}
	if len(updates) != 0 {
		t.Fatalf("usage updates = %+v, want none from an OpenCode that reports no usage", updates)
	}
}

func TestOpenCodeUsesTheTurnTokensAsLatestWithoutAUsageUpdate(t *testing.T) {
	var updates []worker.UsageUpdate
	_, _, err := runScriptedPrompt(t, func(s *Session) {
		s.ObserveUsage = func(update worker.UsageUpdate) { updates = append(updates, update) }
	}, replyChunk, endTurnTokens)
	if err != nil {
		t.Fatal(err)
	}
	if len(updates) != 1 || updates[0].Latest == nil || *updates[0].Latest != updates[0].Increase || updates[0].ContextWindow != 0 {
		t.Fatalf("usage updates = %+v", updates)
	}
}
