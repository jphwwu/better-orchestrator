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
