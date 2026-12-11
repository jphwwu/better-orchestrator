package claudecode

import (
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// claudeUsage is the token usage Claude Code puts in assistant messages and in
// its result events. Input is counted without the cache; the counts are
// converted to the way Codex counts them (input includes the cache) when they
// are reported.
type claudeUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
}

func (u claudeUsage) counts() worker.TokenCounts {
	input := u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens
	return worker.TokenCounts{
		TotalTokens:           input + u.OutputTokens,
		InputTokens:           input,
		CachedInputTokens:     u.CacheReadInputTokens,
		CacheWriteInputTokens: u.CacheCreationInputTokens,
		OutputTokens:          u.OutputTokens,
	}
}

// requestUsage collects what Claude Code says about one request's usage. A
// request is one process, so its result event is per request; a message sent
// now makes a writer's process answer several turns, each with a result.
type requestUsage struct {
	// apiKeySource comes from system/init: where the API key of the session
	// came from, or "none".
	apiKeySource string
	// messages holds the usage of each completed assistant message by its ID,
	// which stands in for the totals of a request that was stopped before its
	// result. Subagent messages are left out, as Claude Code's own usage
	// leaves them out.
	messages map[string]claudeUsage
	// results is the sum of the usage of every result event; it is per turn.
	results     claudeUsage
	seenResult  bool
	resultsSeen int
	// totalCost is the latest total_cost_usd, a running total.
	totalCost *float64
}

func (u *requestUsage) observeMessage(id string, usage *claudeUsage) {
	if usage == nil || id == "" {
		return
	}
	if u.messages == nil {
		u.messages = make(map[string]claudeUsage)
	}

	// The same message arrives once per content block; the last one counts.
	u.messages[id] = *usage
}

func (u *requestUsage) observeResult(event streamEvent) {
	u.seenResult = true
	if event.Usage != nil {
		u.results.InputTokens += event.Usage.InputTokens
		u.results.CacheCreationInputTokens += event.Usage.CacheCreationInputTokens
		u.results.CacheReadInputTokens += event.Usage.CacheReadInputTokens
		u.results.OutputTokens += event.Usage.OutputTokens
		u.resultsSeen++
	}
	if event.TotalCostUSD != nil {
		u.totalCost = event.TotalCostUSD
	}
}

// billing says how the worker is billed. Claude Code reports where the API key
// came from: a key means API billing; none means the session signed in another
// way, which is a subscription when the worker's login is a claude.ai account.
func (u *requestUsage) billing(subscription bool) string {
	switch u.apiKeySource {
	case "":
		return ""
	case "none":
		if subscription {
			return worker.BillingSubscription
		}
		return worker.BillingOther
	default:
		return worker.BillingAPIKey
	}
}

// report returns the request's usage, and false when Claude Code reported none.
// costBase is the running total of the session before this request: Claude
// Code restores the session's totals when a request resumes it, so the
// request's own API-price equivalent is the difference. A total below the base
// (an older Claude Code started each request at zero) is the request's own.
func (u *requestUsage) report(costBase float64, subscription bool) (worker.RequestUsage, bool) {
	usage := worker.RequestUsage{Billing: u.billing(subscription)}
	switch {
	case u.seenResult && u.resultsSeen > 0:
		usage.Tokens, usage.HasTokens = u.results.counts(), true
	case len(u.messages) > 0:
		var sum claudeUsage
		for _, message := range u.messages {
			sum.InputTokens += message.InputTokens
			sum.CacheCreationInputTokens += message.CacheCreationInputTokens
			sum.CacheReadInputTokens += message.CacheReadInputTokens
			sum.OutputTokens += message.OutputTokens
		}
		usage.Tokens, usage.HasTokens = sum.counts(), true
	}

	if u.seenResult {
		usage.Final = true
		if u.totalCost != nil {
			cost := *u.totalCost
			if cost >= costBase {
				cost -= costBase
			}
			usage.APIPriceUSD = &cost
		}
	}

	return usage, usage.HasTokens || usage.APIPriceUSD != nil
}
