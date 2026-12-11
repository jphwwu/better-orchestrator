package opencode

import (
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const usageUpdateInterval = 2 * time.Second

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
	observe    func(worker.UsageUpdate)
	tokens     worker.TokenCounts
	hasTotals  bool
	lastReport time.Time
	pending    *time.Timer

	// contextUsed and contextSize come from OpenCode's usage_update: the
	// last model call's tokens and the model's context window.
	hasContext  bool
	contextUsed int64
	contextSize int64

	// cost is the latest cumulative cost of the session in USD, as OpenCode
	// reports it with a usage_update.
	cost    float64
	hasCost bool
}

// openCodeCost is the cost field of a usage_update.
type openCodeCost struct {
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
}

// recordCost keeps OpenCode's cumulative session cost. Only USD counts: a
// figure in another unit is not converted.
func (u *turnUsage) recordCost(cost *openCodeCost) {
	if cost == nil || cost.Currency != "USD" || cost.Amount < 0 {
		return
	}

	u.cost, u.hasCost = cost.Amount, true
}

// requestUsage is what the request reports about its usage: the prompts'
// tokens and, when the session's earlier cost is known, OpenCode's cost for
// this request. final says OpenCode answered every prompt of the request.
func (s *Session) requestUsage(u *turnUsage, final bool) (worker.RequestUsage, bool) {
	usage := worker.RequestUsage{Tokens: u.tokens, HasTokens: u.hasTotals, Final: u.hasTotals && final}
	if u.hasCost {
		// A resumed session starts with an unknown earlier cost: the first
		// request only learns the base, the next ones count from it.
		if s.costBaseKnown && u.cost >= s.costBase {
			cost := u.cost - s.costBase
			usage.RuntimeCostUSD = &cost
		}
		s.costBase, s.costBaseKnown = u.cost, true
	}

	return usage, usage.HasTokens || usage.RuntimeCostUSD != nil
}

func (u *turnUsage) recordContext(used, size int64) {
	if used <= 0 || size <= 0 {
		return
	}

	u.contextUsed, u.contextSize, u.hasContext = used, size, true
	if u.observe == nil || u.pending != nil {
		return
	}

	if delay := time.Until(u.lastReport.Add(usageUpdateInterval)); delay > 0 {
		u.pending = time.NewTimer(delay)
		return
	}

	u.publishContext()
}

func (u *turnUsage) publishContext() {
	u.pending = nil
	u.lastReport = time.Now()
	u.observe(u.contextUpdate())
}

func (u *turnUsage) contextUpdate() worker.UsageUpdate {
	return worker.UsageUpdate{
		Latest: &worker.TokenCounts{TotalTokens: u.contextUsed}, ContextWindow: u.contextSize,
	}
}

func (u *turnUsage) addPrompt(usage *promptUsage) {
	if usage == nil {
		return
	}
	u.tokens = u.tokens.Add(usage.counts())
	u.hasTotals = true
}

func (u *turnUsage) finish() {
	hadPending := u.pending != nil
	if hadPending {
		u.pending.Stop()
		u.pending = nil
	}

	if u.observe == nil || !u.hasTotals && !hadPending {
		return
	}

	update := worker.UsageUpdate{Latest: &u.tokens}
	if u.hasContext {
		update = u.contextUpdate()
	}
	update.Increase = u.tokens
	u.observe(update)
}
