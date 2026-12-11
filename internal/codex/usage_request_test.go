package codex

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// requestSink collects what one request's callback was told.
type requestSink struct {
	input int64
	final bool
}

func (s *requestSink) report(usage worker.RequestUsage) {
	if usage.HasTokens {
		s.input += usage.Tokens.InputTokens
	}
	s.final = s.final || usage.Final
}

func usageSession(t *testing.T) *Session {
	t.Helper()
	session := &Session{context: t.Context(), thread: "thread"}
	session.usageObserver = func(UsageUpdate) {}
	return session
}

// tokenUsageEvent is the notification the App Server sends after a model call:
// the thread's running total, and the turn it belongs to unless turnID is empty.
func tokenUsageEvent(turnID string, total int64) message {
	params := map[string]any{"threadId": "thread", "tokenUsage": map[string]any{
		"total": map[string]any{"totalTokens": total, "inputTokens": total},
		"last":  map[string]any{"totalTokens": total, "inputTokens": total},
	}}
	if turnID != "" {
		params["turnId"] = turnID
	}
	raw, _ := json.Marshal(params)
	return message{Method: "thread/tokenUsage/updated", Params: raw}
}

// startRequest is what Run does before its turn starts: it hands the
// request's callback to the session and binds the turn the server names.
func startRequest(session *Session, sink *requestSink, turnID string) *usageTurn {
	turn := session.beginRequestUsage(sink.report)
	session.bindUsageTurn(turn, turnID)
	return turn
}

func TestTokenUpdateAfterItsTurnEndedIsAttributedToThatTurnNotTheNextRequest(t *testing.T) {
	session := usageSession(t)
	first, second := &requestSink{}, &requestSink{}

	one := startRequest(session, first, "turn-1")
	session.observeUsage(tokenUsageEvent("turn-1", 100))
	session.endRequestUsage(one, true)

	startRequest(session, second, "turn-2")
	session.observeUsage(tokenUsageEvent("turn-1", 160)) // late: the second turn already runs
	session.observeUsage(tokenUsageEvent("turn-2", 200))

	if first.input != 160 || !first.final {
		t.Fatalf("first request = %+v, want its 100 and the late 60, final", first)
	}
	if second.input != 40 || second.final {
		t.Fatalf("second request = %+v, want only its own 40", second)
	}
}

func TestTokenUpdateAfterAnInterruptStaysWithTheInterruptedRequest(t *testing.T) {
	session := usageSession(t)
	interrupted, next := &requestSink{}, &requestSink{}

	one := startRequest(session, interrupted, "turn-1")
	session.observeUsage(tokenUsageEvent("turn-1", 100))
	session.endRequestUsage(one, false) // Codex ended the turn as interrupted

	startRequest(session, next, "turn-2")
	session.observeUsage(tokenUsageEvent("turn-1", 130))
	session.observeUsage(tokenUsageEvent("turn-2", 150))

	if interrupted.input != 130 || interrupted.final {
		t.Fatalf("interrupted request = %+v, want 130 and no final totals", interrupted)
	}
	if next.input != 20 {
		t.Fatalf("next request = %+v, want only its own 20", next)
	}
}

func TestTokenUpdatesAfterSendNowKeepCountingForTheRunningTurn(t *testing.T) {
	session := usageSession(t)
	running := &requestSink{}

	startRequest(session, running, "turn-1")
	session.observeUsage(tokenUsageEvent("turn-1", 100))
	// A message sent now steers turn-1; the server answers with the same turn ID.
	session.observeUsage(tokenUsageEvent("turn-1", 250))

	if running.input != 250 {
		t.Fatalf("request = %+v, want 250: the sent message belongs to the running request", running)
	}
}

func TestTokenUpdateOfAnUnknownTurnReachesNoRequest(t *testing.T) {
	session := usageSession(t)
	running := &requestSink{}

	startRequest(session, running, "turn-1")
	session.observeUsage(tokenUsageEvent("somebody-else", 500))

	if running.input != 0 {
		t.Fatalf("request = %+v, want nothing from a turn it did not run", running)
	}
}

func TestTokenUpdateWithoutATurnIDGoesByTurnStartAndEndOrder(t *testing.T) {
	session := usageSession(t)
	first, second := &requestSink{}, &requestSink{}

	one := startRequest(session, first, "turn-1")
	session.observeUsage(tokenUsageEvent("", 100)) // while turn-1 runs
	session.endRequestUsage(one, true)
	session.observeUsage(tokenUsageEvent("", 130)) // no turn runs: the last one that ended

	startRequest(session, second, "turn-2")
	session.observeUsage(tokenUsageEvent("", 150)) // turn-2 runs

	if first.input != 130 || second.input != 20 {
		t.Fatalf("first = %+v, second = %+v, want 130 and 20", first, second)
	}
}

func TestOnlyTheLastTurnsStayAttributable(t *testing.T) {
	session := usageSession(t)
	sinks := make([]*requestSink, 40)
	for i := range sinks {
		sinks[i] = &requestSink{}
		turn := startRequest(session, sinks[i], fmt.Sprintf("turn-%d", i))
		session.endRequestUsage(turn, true)
	}

	session.observeUsage(tokenUsageEvent("turn-39", 10))
	session.observeUsage(tokenUsageEvent("turn-0", 20)) // long gone
	if sinks[39].input != 10 || sinks[0].input != 0 {
		t.Fatalf("last = %+v, first = %+v", sinks[39], sinks[0])
	}
}
