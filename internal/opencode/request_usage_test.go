package opencode

import (
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// OpenCode's usage_update carries the session's cumulative cost.
const (
	costAfterFirstCall  = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-1","update":{"sessionUpdate":"usage_update","used":5300,"size":200000,"cost":{"amount":0.25,"currency":"USD"}}}}`
	costAfterSecondCall = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-1","update":{"sessionUpdate":"usage_update","used":6000,"size":200000,"cost":{"amount":0.75,"currency":"USD"}}}}`
	costInAnotherUnit   = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-1","update":{"sessionUpdate":"usage_update","used":6000,"size":200000,"cost":{"amount":9,"currency":"EUR"}}}}`
)

func collectRequestUsage(t *testing.T, configure func(*Session), lines ...string) []worker.RequestUsage {
	t.Helper()
	reports, err := collectRequestUsageAndError(t, configure, lines...)
	if err != nil {
		t.Fatal(err)
	}

	return reports
}

func collectRequestUsageAndError(t *testing.T, configure func(*Session), lines ...string) ([]worker.RequestUsage, error) {
	t.Helper()
	var reports []worker.RequestUsage
	_, _, err := runScriptedPrompt(t, func(s *Session) {
		s.ObserveRequestUsage = func(usage worker.RequestUsage) { reports = append(reports, usage) }
		if configure != nil {
			configure(s)
		}
	}, lines...)

	return reports, err
}

func TestRequestReportsItsPromptTokensAndOpenCodesCostAsFinalTotals(t *testing.T) {
	reports := collectRequestUsage(t, func(s *Session) { s.costBaseKnown = true }, replyChunk, costAfterFirstCall, costAfterSecondCall, endTurnTokens)

	if len(reports) != 1 || !reports[0].Final || !reports[0].HasTokens || reports[0].Tokens.TotalTokens != 12000 {
		t.Fatalf("reports = %+v, want one final report with the prompt's tokens", reports)
	}
	if got := reports[0].RuntimeCostUSD; got == nil || *got != 0.75 {
		t.Fatalf("cost = %v, want OpenCode's $0.75", got)
	}
	if reports[0].APIPriceUSD != nil {
		t.Fatalf("OpenCode's figure is not an API-price equivalent: %+v", reports[0])
	}
}

func TestRequestCostIsTheSessionsCostSinceTheRequestBefore(t *testing.T) {
	var session *Session
	reports := collectRequestUsage(t, func(s *Session) {
		session = s
		s.costBaseKnown, s.costBase = true, 0.25
	}, replyChunk, costAfterSecondCall, endTurnTokens)

	if got := reports[0].RuntimeCostUSD; got == nil || *got < 0.4999 || *got > 0.5001 {
		t.Fatalf("cost = %v, want 0.75 - 0.25", got)
	}
	if session.costBase != 0.75 {
		t.Fatalf("base = %v, want the next request to count from 0.75", session.costBase)
	}
}

func TestRequestOnAResumedSessionHasNoCostUntilTheBaseIsKnown(t *testing.T) {
	var session *Session
	reports := collectRequestUsage(t, func(s *Session) { session = s }, replyChunk, costAfterFirstCall, endTurnTokens)

	if reports[0].RuntimeCostUSD != nil {
		t.Fatalf("cost = %v, want none: the session's earlier cost is unknown", *reports[0].RuntimeCostUSD)
	}
	if !session.costBaseKnown || session.costBase != 0.25 {
		t.Fatalf("base = %v (known %t), want it learned for the next request", session.costBase, session.costBaseKnown)
	}
}

func TestACostInAnotherCurrencyIsNotReported(t *testing.T) {
	reports := collectRequestUsage(t, func(s *Session) { s.costBaseKnown = true }, replyChunk, costInAnotherUnit, endTurnTokens)

	if reports[0].RuntimeCostUSD != nil {
		t.Fatalf("cost = %v, want none for a currency that is not USD", *reports[0].RuntimeCostUSD)
	}
}

func TestRequestWithoutUsageReportsNothing(t *testing.T) {
	if reports := collectRequestUsage(t, nil, replyChunk, endTurn); len(reports) != 0 {
		t.Fatalf("reports = %+v, want none: a request without counts is not reported, never 0", reports)
	}
}

func TestRequestThatEndedWithoutPromptTotalsIsPartial(t *testing.T) {
	// The context use arrived, the prompt's answer with the totals did not.
	// OpenCode stops the prompt without totals: the request fails.
	reports, _ := collectRequestUsageAndError(t, func(s *Session) { s.costBaseKnown = true }, replyChunk, costAfterFirstCall, `{"jsonrpc":"2.0","id":1,"result":{"stopReason":"cancelled"}}`)

	if len(reports) != 1 || reports[0].Final || reports[0].HasTokens {
		t.Fatalf("reports = %+v, want a partial report without tokens", reports)
	}
	if got := reports[0].RuntimeCostUSD; got == nil || *got != 0.25 {
		t.Fatalf("cost = %v, want the $0.25 seen so far", got)
	}
}
