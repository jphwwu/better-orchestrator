package codex

import (
	"encoding/json"
	"slices"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// TokenCounts are the token totals of one model turn.
type TokenCounts = worker.TokenCounts

// UsageUpdate reports a turn's token usage and effective model settings.
type UsageUpdate = worker.UsageUpdate

// usageTurn is one request's turn as far as usage is concerned: where the
// counts of the turn go, kept after the turn ended because the App Server
// sends token counts late.
type usageTurn struct {
	id    string
	sink  func(worker.RequestUsage)
	ended bool
}

// maxUsageTurns bounds how many ended turns can still be told a late count.
const maxUsageTurns = 16

type threadUsage struct {
	// turns are the requests' turns, the oldest first; running is the turn
	// of the request in progress. Counts are attributed to a turn by the
	// turn ID of the notification.
	turns        []*usageTurn
	running      *usageTurn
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
		TurnID   string `json:"turnId"`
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
	s.attributeUsage(notification.TurnID, increase)
}

// beginRequestUsage opens the usage record of a request's turn; sink receives
// the counts that belong to the turn, also after Run returned.
func (s *Session) beginRequestUsage(sink func(worker.RequestUsage)) *usageTurn {
	turn := &usageTurn{sink: sink}
	s.usage.running = turn
	s.usage.turns = append(s.usage.turns, turn)
	if extra := len(s.usage.turns) - maxUsageTurns; extra > 0 {
		s.usage.turns = s.usage.turns[extra:]
	}

	return turn
}

// bindUsageTurn tells a request's usage which turn the App Server started
// for it.
func (s *Session) bindUsageTurn(turn *usageTurn, id string) {
	if turn.id == "" {
		turn.id = id
	}
}

// endRequestUsage closes the request's turn. Counts may still arrive for it.
// completed says the turn ended as completed, which makes the counts final;
// an interrupted or failed turn leaves them partial.
func (s *Session) endRequestUsage(turn *usageTurn, completed bool) {
	turn.ended = true
	if s.usage.running == turn {
		s.usage.running = nil
	}
	if completed && turn.sink != nil {
		turn.sink(worker.RequestUsage{Final: true})
	}
}

// attributeUsage hands the increase of a token update to the request whose
// turn it belongs to, by the turn ID of the notification. A turn that no
// request ran (or that is too old to remember) takes none. An App Server that
// sends no turn ID gets the order of turn start and end: the running turn,
// else the one that ended last.
func (s *Session) attributeUsage(turnID string, increase TokenCounts) {
	var target *usageTurn
	switch {
	case turnID != "":
		for _, turn := range slices.Backward(s.usage.turns) {
			if turn.id == turnID {
				target = turn
				break
			}
		}
	case s.usage.running != nil:
		target = s.usage.running
	case len(s.usage.turns) > 0:
		target = s.usage.turns[len(s.usage.turns)-1]
	}

	if target != nil && target.sink != nil {
		target.sink(worker.RequestUsage{Tokens: worker.TokenCounts(increase), HasTokens: true})
	}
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
	if s.usage.running != nil {
		s.bindUsageTurn(s.usage.running, turnID)
	}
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
