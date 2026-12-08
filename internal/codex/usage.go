package codex

import (
	"encoding/json"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// TokenCounts are the token totals of one model turn.
type TokenCounts = worker.TokenCounts

// UsageUpdate reports a turn's token usage and effective model settings.
type UsageUpdate = worker.UsageUpdate

type threadUsage struct {
	total        TokenCounts
	hasTotal     bool
	modelTurnID  string
	reroutedFrom string
	reroutedTo   string
}

func increaseOver(counts, previous TokenCounts) TokenCounts {
	return TokenCounts{
		TotalTokens:           max(counts.TotalTokens-previous.TotalTokens, 0),
		InputTokens:           max(counts.InputTokens-previous.InputTokens, 0),
		CachedInputTokens:     max(counts.CachedInputTokens-previous.CachedInputTokens, 0),
		CacheWriteInputTokens: max(counts.CacheWriteInputTokens-previous.CacheWriteInputTokens, 0),
		OutputTokens:          max(counts.OutputTokens-previous.OutputTokens, 0),
		ReasoningOutputTokens: max(counts.ReasoningOutputTokens-previous.ReasoningOutputTokens, 0),
	}
}

func (s *Session) observeUsage(event message) {
	if s.usageObserver == nil || s.thread == "" || event.ID != nil {
		return
	}

	switch event.Method {
	case "thread/tokenUsage/updated":
		s.recordTokenUsage(event.Params)
	case "turn/started":
		s.startModelUsage(event.Params)
	case "model/rerouted":
		s.recordModelReroute(event.Params)
	}
}

func (s *Session) recordTokenUsage(body json.RawMessage) {
	var notification struct {
		ThreadID string `json:"threadId"`
		Usage    struct {
			Total         *TokenCounts `json:"total"`
			Latest        *TokenCounts `json:"last"`
			ContextWindow int64        `json:"modelContextWindow"`
		} `json:"tokenUsage"`
	}
	if err := json.Unmarshal(body, &notification); err != nil || notification.ThreadID != s.thread {
		return
	}

	usage := notification.Usage
	if usage.Total == nil || usage.Latest == nil || usage.Total.TotalTokens < 0 || usage.Latest.TotalTokens < 0 {
		return
	}

	if s.usage.hasTotal && usage.Total.TotalTokens <= s.usage.total.TotalTokens {
		return
	}

	increase := increaseOver(*usage.Total, s.usage.total)
	s.usage.total = s.usage.total.Add(increase)
	s.usage.hasTotal = true
	s.usageObserver(UsageUpdate{
		Latest: usage.Latest, Increase: increase, ContextWindow: usage.ContextWindow,
	})
}

func (s *Session) startModelUsage(body json.RawMessage) {
	var notification turnNotification
	if err := json.Unmarshal(body, &notification); err != nil || notification.ThreadID != s.thread {
		return
	}

	turnID := notification.Turn.ID
	if s.turn == nil || turnID == "" || (s.turn.turnID != "" && s.turn.turnID != turnID) || s.usage.modelTurnID == turnID {
		return
	}

	s.usage.modelTurnID = turnID
	s.usage.reroutedFrom, s.usage.reroutedTo = "", ""
	s.publishUsageSettings()
}

func (s *Session) recordModelReroute(body json.RawMessage) {
	var notification struct {
		ThreadID string `json:"threadId"`
		TurnID   string `json:"turnId"`
		From     string `json:"fromModel"`
		To       string `json:"toModel"`
	}
	if err := json.Unmarshal(body, &notification); err != nil || notification.ThreadID != s.thread {
		return
	}

	if s.turn == nil || notification.TurnID != s.turn.turnID || notification.TurnID == "" || notification.From == "" || notification.To == "" {
		return
	}

	if s.usage.reroutedFrom == "" {
		s.usage.reroutedFrom = notification.From
	}

	s.usage.reroutedTo = notification.To
	s.publishUsageSettings()
}

func (s *Session) SetUsageObserver(observer func(UsageUpdate)) {
	s.usageObserver = observer
	s.publishUsageSettings()
}

func (s *Session) publishUsageSettings() {
	if s.usageObserver == nil || (s.settings.Model == "" && s.usage.reroutedTo == "") {
		return
	}

	requested, effective := s.settings.Model, s.settings.Model
	if s.usage.reroutedTo != "" {
		requested, effective = s.usage.reroutedFrom, s.usage.reroutedTo
	}

	s.usageObserver(UsageUpdate{
		RequestedModel: requested, EffectiveModel: effective,
		EffectiveEffort: s.settings.Effort, VerifiedModel: s.settings.Model,
	})
}
