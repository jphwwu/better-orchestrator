package opencode

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"testing/synctest"
	"time"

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
	if len(updates) != 2 {
		t.Fatalf("usage updates = %+v, want live context and final turn totals", updates)
	}
	update := updates[1]
	if update.Increase != turn || update.Latest == nil || update.Latest.TotalTokens != 5300 || update.ContextWindow != 200000 {
		t.Fatalf("usage update = %+v (latest %+v), want the turn's tokens and the context use", update, update.Latest)
	}
}

func TestOpenCodePublishesTheLatestUsageWhileThePromptWaits(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		events := make(chan message, 4)
		var updates []worker.UsageUpdate
		session := &Session{context: ctx, input: writer, updates: events, sessionID: "session-1",
			ObserveUsage: func(update worker.UsageUpdate) { updates = append(updates, update) },
		}
		send := func(line string) {
			t.Helper()
			var event message
			if err := json.Unmarshal([]byte(line), &event); err != nil {
				t.Fatal(err)
			}
			events <- event
		}
		go func() {
			if _, err := session.Run(ctx, "Review the checkout.", nil, func(string) {}); err != nil {
				t.Error(err)
			}
		}()

		send(usageUpdate)
		synctest.Wait()
		if len(updates) != 1 || updates[0].Latest == nil || updates[0].Latest.TotalTokens != 5300 || updates[0].Increase.TotalTokens != 0 {
			t.Fatalf("after the first event, usage updates = %+v, want immediate context of 5300", updates)
		}

		send(`{"method":"session/update","params":{"sessionId":"session-1","update":{"sessionUpdate":"usage_update","used":7000,"size":200000}}}`)
		send(`{"method":"session/update","params":{"sessionId":"session-1","update":{"sessionUpdate":"usage_update","used":9000,"size":200000}}}`)
		synctest.Wait()
		if len(updates) != 1 {
			t.Fatalf("rapid events produced %d updates, want them coalesced", len(updates))
		}

		time.Sleep(3 * time.Second)
		synctest.Wait()
		if len(updates) != 2 || updates[1].Latest == nil || updates[1].Latest.TotalTokens != 9000 || updates[1].Increase.TotalTokens != 0 {
			t.Fatalf("while waiting for the prompt, usage updates = %+v, want latest context of 9000", updates)
		}

		send(endTurnTokens)
		synctest.Wait()
		if len(updates) != 3 || updates[2].Increase.TotalTokens != 12000 || updates[2].Latest == nil || updates[2].Latest.TotalTokens != 9000 {
			t.Fatalf("after the prompt, usage updates = %+v, want final total of 12000 and context of 9000", updates)
		}
	})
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
