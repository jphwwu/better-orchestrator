package integration

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// A fake Claude Code that answers each --print process with the events Claude
// Code 2.1 streams: init with apiKeySource, one assistant message and a result
// with the turn's usage and the session's running total_cost_usd, which grows
// across requests because a resumed session restores its totals.
func fakeClaudeWithCost(t *testing.T, apiKeySource string) {
	t.Helper()
	profile := t.TempDir()
	fixture := filepath.Join(profile, "claude")
	script := fmt.Sprintf(`#!/bin/sh
case "$1" in
--version) printf '%%s\n' '2.1.332 (Claude Code)' ;;
--restricted) printf '%%s\n' '{"loggedIn":true,"apiProvider":"firstParty","authMethod":"claude.ai"}' ;;
--print)
    for session_id; do :; done
    cat >/dev/null
    n=$(cat "$TMPDIR/count" 2>/dev/null || echo 0)
    n=$((n + 1))
    echo "$n" > "$TMPDIR/count"
    case "$n" in 1) total=0.30; input=1000; output=100 ;; *) total=0.55; input=2000; output=200 ;; esac
    printf '{"type":"system","subtype":"init","session_id":"%%s","permissionMode":"plan","tools":["Glob","Grep","Read"],"mcp_servers":[],"model":"claude-fixture","apiKeySource":"%[2]s"}\n' "$session_id"
    printf '{"type":"assistant","session_id":"%%s","message":{"id":"msg_%%s","content":[{"type":"text","text":"Reviewed."}],"usage":{"input_tokens":1,"output_tokens":1}}}\n' "$session_id" "$n"
    printf '{"type":"result","subtype":"success","session_id":"%%s","is_error":false,"result":"Reviewed.","total_cost_usd":%%s,"usage":{"input_tokens":%%s,"cache_read_input_tokens":500,"output_tokens":%%s}}\n' "$session_id" "$total" "$input" "$output"
    ;;
esac
`, "", apiKeySource)
	if err := os.WriteFile(fixture, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_CLAUDE", fixture)
	t.Setenv("CLAUDE_CONFIG_DIR", profile)
}

func TestClaudeCodeRequestsShowTheirOwnTokensAndAPIPriceEquivalentAndKeepThemAcrossARestart(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires the macOS sandbox")
	}
	fakeClaudeWithCost(t, "none")

	h := newSessionFixture(t)
	first := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--repo", h.repo, "--task", "Review the checkout.")
	if result := cliJSON[testRequest](h, "wait", first.RequestID); result.Status != "completed" {
		t.Fatalf("first request = %+v", result)
	}
	second := cliJSON[testReceipt](h, "submit", "--worker", first.WorkerID, "--task", "Review it again.")
	if result := cliJSON[testRequest](h, "wait", second.RequestID); result.Status != "completed" {
		t.Fatalf("second request = %+v", result)
	}

	check := func(label string) {
		t.Helper()
		one := cliJSON[core.RequestStatus](h, "status", first.RequestID)
		two := cliJSON[core.RequestStatus](h, "status", second.RequestID)
		for _, test := range []struct {
			name         string
			cost         *core.CostRecord
			input, usd   float64
			outputTokens int64
		}{{"first", one.Cost, 1500, 0.30, 100}, {"second", two.Cost, 2500, 0.25, 200}} {
			cost := test.cost
			if cost == nil || cost.State != core.CostMeasured || cost.Tokens == nil || float64(cost.Tokens.InputTokens) != test.input || cost.Tokens.OutputTokens != test.outputTokens {
				t.Fatalf("%s: %s request cost = %+v, want its own tokens, not the worker's total", label, test.name, cost)
			}
			if cost.APIPriceEquivalentUSD == nil || *cost.APIPriceEquivalentUSD < test.usd-0.0001 || *cost.APIPriceEquivalentUSD > test.usd+0.0001 || cost.Billing != "subscription" {
				t.Fatalf("%s: %s request cost = %+v, want $%.2f API-price equivalent on a subscription", label, test.name, cost, test.usd)
			}
			if !strings.Contains(cost.Summary, "API-price equivalent (subscription)") || strings.Contains(cost.Summary, "measured cost") {
				t.Fatalf("%s: summary %q", label, cost.Summary)
			}
		}
	}
	check("before the restart")

	h.crash()
	h.startService()
	check("after the restart")
}

// A fake Claude Code whose total_cost_usd is cumulative per native session,
// as Claude Code 2.1.341 reports it (measured on December 11, 2026): every
// process adds its own cost to the total of the session it starts or resumes.
// A sandboxed process keeps files only in its launch's TMPDIR, which a service
// restart replaces, so a resumed session the fake has no total for stands for
// one that already holds the first request's cost.
func fakeClaudeWithSessionTotals(t *testing.T) {
	t.Helper()
	profile := t.TempDir()
	fixture := filepath.Join(profile, "claude")
	script := `#!/bin/sh
case "$1" in
--version) printf '%s\n' '2.1.341 (Claude Code)' ;;
--restricted) printf '%s\n' '{"loggedIn":true,"apiProvider":"firstParty","authMethod":"claude.ai"}' ;;
--print)
    flag=""
    for argument; do previous="$flag"; flag="$argument"; done
    session_id="$flag"
    own=30
    task=$(cat)
    case "$task" in *again*) own=25 ;; esac
    before=$(cat "$TMPDIR/total-$session_id" 2>/dev/null || { [ "$previous" = --resume ] && echo 30; } || echo 0)
    total=$((before + own))
    echo "$total" > "$TMPDIR/total-$session_id"
    printf '{"type":"system","subtype":"init","session_id":"%s","permissionMode":"plan","tools":["Glob","Grep","Read"],"mcp_servers":[],"model":"claude-fixture","apiKeySource":"none"}\n' "$session_id"
    printf '{"type":"assistant","session_id":"%s","message":{"id":"msg_%s","content":[{"type":"text","text":"Reviewed."}],"usage":{"input_tokens":1,"output_tokens":1}}}\n' "$session_id" "$own"
    case "$task" in
        *'Hold the conformance turn.'*)
            printf '{"type":"stream_event","session_id":"%s","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Conformance partial."}}}\n' "$session_id"
            exec /bin/sleep 60
            ;;
    esac
    printf '{"type":"result","subtype":"success","session_id":"%s","is_error":false,"result":"Reviewed with %s.","total_cost_usd":0.%02d,"usage":{"input_tokens":4,"output_tokens":4}}\n' "$session_id" "$previous" "$total"
    ;;
esac
`
	if err := os.WriteFile(fixture, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_CLAUDE", fixture)
	t.Setenv("CLAUDE_CONFIG_DIR", profile)
}

func TestAClaudeCodeRequestShowsOnlyItsOwnAPIPriceEquivalentAlsoAfterAServiceRestart(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires the macOS sandbox")
	}
	fakeClaudeWithSessionTotals(t)

	h := newSessionFixture(t)
	first := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--repo", h.repo, "--task", "Review the checkout.")
	if result := cliJSON[testRequest](h, "wait", first.RequestID); result.Status != "completed" {
		t.Fatalf("first request = %+v", result)
	}
	second := cliJSON[testReceipt](h, "submit", "--worker", first.WorkerID, "--task", "Review it again.")
	if result := cliJSON[testRequest](h, "wait", second.RequestID); result.Status != "completed" {
		t.Fatalf("second request = %+v", result)
	}
	h.crash()
	h.startService()
	third := cliJSON[testReceipt](h, "submit", "--worker", first.WorkerID, "--task", "Review it again after the restart.")
	if result := cliJSON[testRequest](h, "wait", third.RequestID); result.Status != "completed" {
		t.Fatalf("third request = %+v", result)
	}

	for _, test := range []struct {
		requestID string
		usd       float64
	}{{first.RequestID, 0.30}, {second.RequestID, 0.25}, {third.RequestID, 0.25}} {
		status := cliJSON[core.RequestStatus](h, "status", test.requestID)
		cost := status.Cost
		if cost == nil || cost.APIPriceEquivalentUSD == nil || *cost.APIPriceEquivalentUSD < test.usd-0.0001 || *cost.APIPriceEquivalentUSD > test.usd+0.0001 {
			t.Fatalf("cost of %s (%s) = %+v, want its own $%.2f", test.requestID, status.Reply, cost, test.usd)
		}
	}
}

func TestClaudeCodeOnAnAPIKeyShowsTheBillingNextToTheFigure(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires the macOS sandbox")
	}
	fakeClaudeWithCost(t, "ANTHROPIC_API_KEY")

	h := newSessionFixture(t)
	receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--repo", h.repo, "--task", "Review the checkout.")
	if result := cliJSON[testRequest](h, "wait", receipt.RequestID); result.Status != "completed" {
		t.Fatalf("request = %+v", result)
	}

	cost := cliJSON[core.RequestStatus](h, "status", receipt.RequestID).Cost
	if cost == nil || cost.Billing != "api_key" || cost.APIPriceEquivalentUSD == nil || !strings.Contains(cost.Summary, "API-price equivalent (API key)") {
		t.Fatalf("cost = %+v, want the API key billing", cost)
	}
}
