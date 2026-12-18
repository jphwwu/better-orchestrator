package claudecode

import (
	"encoding/json"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// Events as Claude Code's stream-json output carries them.
const (
	initSubscription = `{"type":"system","subtype":"init","session_id":"s1","apiKeySource":"none","model":"claude-opus-5-5"}`
	initAPIKey       = `{"type":"system","subtype":"init","session_id":"s1","apiKeySource":"ANTHROPIC_API_KEY","model":"claude-opus-5-5"}`
	firstMessage     = `{"type":"assistant","session_id":"s1","message":{"id":"msg_1","content":[{"type":"text","text":"Looking."}],"usage":{"input_tokens":10,"cache_creation_input_tokens":200,"cache_read_input_tokens":3000,"output_tokens":40}}}`
	// A message of several blocks arrives as several events with the same
	// message ID and usage; it counts once.
	firstMessageAgain = `{"type":"assistant","session_id":"s1","message":{"id":"msg_1","content":[{"type":"text","text":"Looking."}],"usage":{"input_tokens":10,"cache_creation_input_tokens":200,"cache_read_input_tokens":3000,"output_tokens":40}}}`
	secondMessage     = `{"type":"assistant","session_id":"s1","message":{"id":"msg_2","content":[{"type":"text","text":"Done."}],"usage":{"input_tokens":5,"cache_creation_input_tokens":0,"cache_read_input_tokens":3200,"output_tokens":60}}}`
	subagentMessage   = `{"type":"assistant","session_id":"s1","parent_tool_use_id":"toolu_1","message":{"id":"msg_sub","content":[],"usage":{"input_tokens":9000,"output_tokens":9000}}}`
	finalResult       = `{"type":"result","subtype":"success","session_id":"s1","is_error":false,"result":"Done.","total_cost_usd":0.3,"usage":{"input_tokens":15,"cache_creation_input_tokens":200,"cache_read_input_tokens":6200,"output_tokens":100}}`
)

func streamOf(t *testing.T, lines ...string) *turnUpdates {
	t.Helper()
	turn := &turnUpdates{id: "s1", tool: func(runtime.ToolUpdate) {}, reply: func(string) {}}
	for _, line := range lines {
		var event streamEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		turn.observe(event)
	}
	return turn
}

func TestResultEventGivesTheRequestsTokensAndTheAPIPriceEquivalent(t *testing.T) {
	turn := streamOf(t, initSubscription, firstMessage, firstMessageAgain, secondMessage, subagentMessage, finalResult)

	usage, ok := turn.usage.report(0, true)
	if !ok || !usage.Final || !usage.HasTokens {
		t.Fatalf("report = %+v, %t, want final totals", usage, ok)
	}
	// Input includes the cache reads and writes, as Codex counts it.
	want := worker.TokenCounts{
		TotalTokens: 6415 + 100, InputTokens: 15 + 200 + 6200, CachedInputTokens: 6200, CacheWriteInputTokens: 200, OutputTokens: 100,
	}
	if usage.Tokens != want {
		t.Fatalf("tokens = %+v, want the result event's %+v, not the sum of the messages", usage.Tokens, want)
	}
	if usage.APIPriceUSD == nil || *usage.APIPriceUSD != 0.3 || usage.Billing != worker.BillingSubscription {
		t.Fatalf("usage = %+v, want $0.30 with subscription billing", usage)
	}
}

func TestApiKeySourceDecidesTheBilling(t *testing.T) {
	for _, test := range []struct {
		name         string
		init         string
		subscription bool
		want         string
	}{
		{"an API key from the environment", initAPIKey, true, worker.BillingAPIKey},
		{"no key and a claude.ai login", initSubscription, true, worker.BillingSubscription},
		{"no key and another login", initSubscription, false, worker.BillingOther},
		{"no source reported", `{"type":"system","subtype":"init","session_id":"s1"}`, true, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			usage, ok := streamOf(t, test.init, finalResult).usage.report(0, test.subscription)
			if !ok || usage.Billing != test.want {
				t.Fatalf("billing = %q, %t, want %q", usage.Billing, ok, test.want)
			}
		})
	}
}

func TestAResumedSessionsCostIsCountedFromTheEndOfTheRequestBefore(t *testing.T) {
	// Claude Code restores the session's totals when a request resumes it:
	// total_cost_usd then includes the earlier requests.
	first := streamOf(t, initSubscription, finalResult)
	usage, _ := first.usage.report(0, true)
	if *usage.APIPriceUSD != 0.3 {
		t.Fatalf("first request = %v", *usage.APIPriceUSD)
	}

	resumed := streamOf(t, initSubscription, `{"type":"result","subtype":"success","session_id":"s1","total_cost_usd":0.55,"usage":{"input_tokens":4,"output_tokens":6}}`)
	usage, _ = resumed.usage.report(0.3, true)
	if got := *usage.APIPriceUSD; got < 0.2499 || got > 0.2501 {
		t.Fatalf("second request cost = %v, want 0.55 - 0.3", got)
	}
	if usage.Tokens.InputTokens != 4 || usage.Tokens.OutputTokens != 6 {
		t.Fatalf("second request tokens = %+v, want its own", usage.Tokens)
	}

	// A total below the base (Claude Code before 2.1.277 starts at zero) is
	// the request's own.
	older := streamOf(t, initSubscription, `{"type":"result","subtype":"success","session_id":"s1","total_cost_usd":0.1,"usage":{"input_tokens":1,"output_tokens":1}}`)
	usage, _ = older.usage.report(0.55, true)
	if *usage.APIPriceUSD != 0.1 {
		t.Fatalf("cost = %v, want 0.1", *usage.APIPriceUSD)
	}
}

func TestSeveralResultsOfOneRequestSumTheTurnsTokensAndKeepTheLatestCost(t *testing.T) {
	// A message sent now starts another turn in the same process: usage is
	// per turn, total_cost_usd is the running total.
	second := `{"type":"result","subtype":"success","session_id":"s1","total_cost_usd":0.5,"usage":{"input_tokens":20,"output_tokens":30}}`
	turn := streamOf(t, initSubscription, finalResult, second)

	usage, _ := turn.usage.report(0, true)
	if usage.Tokens.OutputTokens != 130 || usage.Tokens.InputTokens != 15+200+6200+20 || *usage.APIPriceUSD != 0.5 {
		t.Fatalf("usage = %+v, want both turns' tokens and the latest total cost", usage)
	}
}

func TestCanceledRequestReportsTheMessagesThatCompletedAsPartial(t *testing.T) {
	turn := streamOf(t, initSubscription, firstMessage, firstMessageAgain, secondMessage, subagentMessage)

	usage, ok := turn.usage.report(0, true)
	if !ok || usage.Final || !usage.HasTokens {
		t.Fatalf("report = %+v, %t, want counts that are not final", usage, ok)
	}
	if usage.Tokens.OutputTokens != 100 || usage.Tokens.InputTokens != 10+200+3000+5+3200 || usage.APIPriceUSD != nil {
		t.Fatalf("tokens = %+v, cost %v, want the two messages once each, and no dollar figure without a result", usage.Tokens, usage.APIPriceUSD)
	}
}

func TestRequestThatStreamedNothingReportsNothing(t *testing.T) {
	if usage, ok := streamOf(t, initSubscription).usage.report(0, true); ok {
		t.Fatalf("report = %+v, want none: a request without counts is not reported, never 0", usage)
	}
}

func TestMCPToolUseNamesItsServer(t *testing.T) {
	for name, want := range map[string]string{
		"mcp__docs__search":                     "docs",
		"mcp__better_orchestrator__github_read": "better_orchestrator",
		"mcp__docs":                             "",
		"Bash":                                  "",
		"mcp____search":                         "",
	} {
		var got runtime.ToolUpdate
		turn := &turnUpdates{id: "s1", tool: func(update runtime.ToolUpdate) { got = update }}
		turn.startTool(contentBlock{ID: "t1", Name: name})
		if got.MCPServer != want {
			t.Errorf("tool %q: MCP server %q, want %q", name, got.MCPServer, want)
		}
	}
}
