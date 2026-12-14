package worker

// TokenCounts are the token totals of one model turn.
type TokenCounts struct {
	TotalTokens           int64 `json:"totalTokens"`
	InputTokens           int64 `json:"inputTokens"`
	CachedInputTokens     int64 `json:"cachedInputTokens"`
	CacheWriteInputTokens int64 `json:"cacheWriteInputTokens"`
	OutputTokens          int64 `json:"outputTokens"`
	ReasoningOutputTokens int64 `json:"reasoningOutputTokens"`
}

// Add sums two token counts.
func (counts TokenCounts) Add(other TokenCounts) TokenCounts {
	return TokenCounts{
		TotalTokens:           counts.TotalTokens + other.TotalTokens,
		InputTokens:           counts.InputTokens + other.InputTokens,
		CachedInputTokens:     counts.CachedInputTokens + other.CachedInputTokens,
		CacheWriteInputTokens: counts.CacheWriteInputTokens + other.CacheWriteInputTokens,
		OutputTokens:          counts.OutputTokens + other.OutputTokens,
		ReasoningOutputTokens: counts.ReasoningOutputTokens + other.ReasoningOutputTokens,
	}
}

// UsageUpdate reports a turn's token usage and the effective model settings
// a backend observed.
type UsageUpdate struct {
	Latest          *TokenCounts
	Increase        TokenCounts
	ContextWindow   int64
	RequestedModel  string
	EffectiveModel  string
	EffectiveEffort string
	VerifiedModel   string
}

// RequestUsage is what a runtime reported about the usage of one request.
// A backend sends it to Request.ObserveRequestUsage, which the core adds to
// the request's cost record: token and dollar reports are increases, so a backend that
// sees several turns of one request, or a late count, sends each part once.
type RequestUsage struct {
	// Tokens are the tokens of this report; HasTokens says the runtime
	// reported any, so a report of nothing never reads as 0 tokens used.
	Tokens    TokenCounts
	HasTokens bool
	// APIPriceUSD is the increase of the API-price equivalent Claude Code
	// computes from its tokens at API list prices; nil when not reported.
	APIPriceUSD *float64
	// RuntimeCostUSD is the increase of the cost figure the runtime itself
	// reports (OpenCode's usage_update); nil when not reported.
	RuntimeCostUSD *float64
	// Credits is the latest measurement for the whole request. A newer
	// checkpoint can fill in or refine the earlier measurement.
	Credits *Credits
	// Billing is how the worker is billed, as the runtime reported it
	// (BillingSubscription, BillingAPIKey or BillingOther); empty when unknown.
	Billing string
	// Final says the runtime closed the request with its totals: the turn
	// completed (Codex), the result event arrived (Claude Code), the prompt
	// answered with its usage (OpenCode). Without it the counts are partial.
	Final bool
}

// How a Claude Code worker is billed, from apiKeySource in system/init.
const (
	// BillingSubscription: no API key, signed in with a claude.ai account.
	BillingSubscription = "subscription"
	// BillingAPIKey: an API key, from the environment, a helper or a login.
	BillingAPIKey = "api_key"
	// BillingOther: no API key and no claude.ai login, for example a cloud
	// provider or a bearer token.
	BillingOther = "other"
)
