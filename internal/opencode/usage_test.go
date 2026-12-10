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
	usageUpdate     = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-1","update":{"sessionUpdate":"usage_update","used":5300,"size":200000,"cost":{"amount":0.01,"currency":"USD"}}}}`
	laterUsage      = `{"method":"session/update","params":{"sessionId":"session-1","update":{"sessionUpdate":"usage_update","used":9000,"size":200000}}}`
	zeroSizeUsage   = `{"method":"session/update","params":{"sessionId":"session-1","update":{"sessionUpdate":"usage_update","used":7000,"size":0}}}`
	zeroTokensUsage = `{"method":"session/update","params":{"sessionId":"session-1","update":{"sessionUpdate":"usage_update","used":0,"size":200000}}}`
	endTurnTokens   = `{"jsonrpc":"2.0","id":1,"result":{"stopReason":"end_turn","usage":{"inputTokens":9000,"outputTokens":700,"totalTokens":12000,"thoughtTokens":300,"cachedReadTokens":1500,"cachedWriteTokens":500}}}`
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
	withUsagePrompt(t, func(t *testing.T, prompt *usagePrompt) {
		prompt.send(t, usageUpdate)
		synctest.Wait()
		requirePromptUsage(t, prompt.updates, 1, 5300, 0)

		prompt.send(t, `{"method":"session/update","params":{"sessionId":"session-1","update":{"sessionUpdate":"usage_update","used":7000,"size":200000}}}`)
		prompt.send(t, laterUsage)
		synctest.Wait()
		requirePromptUsage(t, prompt.updates, 1, 5300, 0)

		time.Sleep(3 * time.Second)
		synctest.Wait()
		requirePromptUsage(t, prompt.updates, 2, 9000, 0)

		prompt.send(t, endTurnTokens)
		synctest.Wait()
		requirePromptUsage(t, prompt.updates, 3, 9000, 12000)
	})
}

func TestOpenCodeFinalUsageIncludesPendingContext(t *testing.T) {
	withUsagePrompt(t, func(t *testing.T, prompt *usagePrompt) {
		prompt.send(t, usageUpdate)
		prompt.send(t, laterUsage)
		synctest.Wait()
		requirePromptUsage(t, prompt.updates, 1, 5300, 0)

		prompt.send(t, endTurnTokens)
		synctest.Wait()
		requirePromptUsage(t, prompt.updates, 2, 9000, 12000)
	})
}

func TestOpenCodeKeepsLiveContextOnCancellation(t *testing.T) {
	withUsagePrompt(t, func(t *testing.T, prompt *usagePrompt) {
		prompt.send(t, usageUpdate)
		prompt.send(t, laterUsage)
		synctest.Wait()
		requirePromptUsage(t, prompt.updates, 1, 5300, 0)

		prompt.cancel()
		synctest.Wait()
		prompt.send(t, `{"jsonrpc":"2.0","id":1,"result":{"stopReason":"cancelled"}}`)
		synctest.Wait()
		requirePromptUsage(t, prompt.updates, 2, 9000, 0)
	})
}

func TestOpenCodeIgnoresInvalidContextUpdates(t *testing.T) {
	withUsagePrompt(t, func(t *testing.T, prompt *usagePrompt) {
		prompt.send(t, zeroSizeUsage)
		prompt.send(t, zeroTokensUsage)
		synctest.Wait()
		if len(prompt.updates) != 0 {
			t.Errorf("invalid context produced usage updates: %+v", prompt.updates)
		}

		prompt.send(t, endTurnTokens)
		synctest.Wait()
		if len(prompt.updates) != 1 || prompt.updates[0].Latest == nil || *prompt.updates[0].Latest != prompt.updates[0].Increase ||
			prompt.updates[0].Increase.TotalTokens != 12000 || prompt.updates[0].ContextWindow != 0 {
			t.Fatalf("usage updates = %+v, want the final totals as latest", prompt.updates)
		}
	})
}

type usagePrompt struct {
	events  chan message
	cancel  context.CancelFunc
	updates []worker.UsageUpdate
}

func (prompt *usagePrompt) send(t *testing.T, line string) {
	t.Helper()
	var event message
	if err := json.Unmarshal([]byte(line), &event); err != nil {
		t.Fatal(err)
	}
	prompt.events <- event
}

func requirePromptUsage(t *testing.T, updates []worker.UsageUpdate, count int, used, increase int64) {
	t.Helper()
	if len(updates) != count {
		t.Fatalf("got %d usage updates, want %d: %+v", len(updates), count, updates)
	}
	last := updates[count-1]
	if last.Latest == nil || last.Latest.TotalTokens != used || last.ContextWindow != 200000 || last.Increase.TotalTokens != increase {
		t.Fatalf("last usage update = %+v (latest %+v), want context %d and increase %d", last, last.Latest, used, increase)
	}
}

func withUsagePrompt(t *testing.T, check func(*testing.T, *usagePrompt)) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		prompt := &usagePrompt{events: make(chan message, 4), cancel: cancel}
		session := &Session{context: t.Context(), input: writer, updates: prompt.events, sessionID: "session-1",
			ObserveUsage: func(update worker.UsageUpdate) { prompt.updates = append(prompt.updates, update) },
		}
		go func() {
			if _, err := session.Run(ctx, "Review the checkout.", nil, func(string) {}); err != nil {
				t.Error(err)
			}
		}()

		check(t, prompt)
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
