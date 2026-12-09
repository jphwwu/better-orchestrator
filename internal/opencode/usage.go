package opencode

import "github.com/jphwwu/better-orchestrator/internal/worker"

// promptUsage is the token usage ACP puts in a session/prompt answer.
// OpenCode 2.4.6 (its cli.acp.turn.run) starts every prompt with fresh turn
// state and sums the tokens of that prompt's model steps into it, so the
// usage covers one prompt, not the session. It counts input without the
// cache and output without reasoning; totalTokens is the sum of input,
// output, reasoning, cache reads and cache writes.
type promptUsage struct {
	TotalTokens       int64 `json:"totalTokens"`
	InputTokens       int64 `json:"inputTokens"`
	OutputTokens      int64 `json:"outputTokens"`
	ThoughtTokens     int64 `json:"thoughtTokens"`
	CachedReadTokens  int64 `json:"cachedReadTokens"`
	CachedWriteTokens int64 `json:"cachedWriteTokens"`
}

// counts returns the usage as Codex counts it: input includes the cache and
// output includes the reasoning.
func (u promptUsage) counts() worker.TokenCounts {
	return worker.TokenCounts{
		TotalTokens:           u.TotalTokens,
		InputTokens:           u.InputTokens + u.CachedReadTokens + u.CachedWriteTokens,
		CachedInputTokens:     u.CachedReadTokens,
		CacheWriteInputTokens: u.CachedWriteTokens,
		OutputTokens:          u.OutputTokens + u.ThoughtTokens,
		ReasoningOutputTokens: u.ThoughtTokens,
	}
}

// turnUsage collects the token usage of one worker request, which can span
// several prompts.
type turnUsage struct {
	tokens   worker.TokenCounts
	reported bool
	// contextUsed and contextSize come from OpenCode's usage_update: the
	// last model call's tokens and the model's context window.
	contextUsed int64
	contextSize int64
}

func (u *turnUsage) addPrompt(usage *promptUsage) {
	if usage == nil {
		return
	}
	u.tokens = u.tokens.Add(usage.counts())
	u.reported = true
}

// update returns the usage update for the request, or false when OpenCode
// reported no token counts.
func (u turnUsage) update() (worker.UsageUpdate, bool) {
	if !u.reported {
		return worker.UsageUpdate{}, false
	}

	latest := u.tokens
	window := int64(0)
	if u.contextUsed > 0 && u.contextSize > 0 {
		// OpenCode reports only the total of the last model call.
		latest = worker.TokenCounts{TotalTokens: u.contextUsed}
		window = u.contextSize
	}
	return worker.UsageUpdate{Latest: &latest, Increase: u.tokens, ContextWindow: window}, true
}
