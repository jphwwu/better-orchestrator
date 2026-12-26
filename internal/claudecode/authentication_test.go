package claudecode

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestClaudeCodeNamesWhyItsLoginFailed(t *testing.T) {
	// The result texts are made up in the shape of Claude Code's "API Error"
	// results; no failed login was recorded with its text. The secret stands
	// for anything a provider might echo back.
	const secret = "sk-ant-fixture-secret-0123456789"
	tests := []struct {
		name    string
		stream  []string
		result  string
		want    []string
		without []string
	}{
		{
			name: "expired login",
			result: `{"type":"result","subtype":"success","is_error":true,"api_error_status":401,` +
				`"result":"Failed to authenticate. API Error: 401 OAuth token has Expired. ` + secret + `","session_id":"session-1"}`,
			want: []string{"API status 401, login expired", "outside the sandbox", "claude -p hi", "claude auth login"},
		},
		{
			name: "other 401",
			result: `{"type":"result","subtype":"success","is_error":true,"api_error_status":401,` +
				`"result":"Failed to authenticate. API Error: 401 invalid x-api-key","session_id":"session-1"}`,
			want:    []string{"API status 401)", "if the login expired", "check the configured credentials"},
			without: []string{"login expired)"},
		},
		{
			name: "401 asking to log in",
			result: `{"type":"result","subtype":"success","is_error":true,"api_error_status":401,` +
				`"result":"Invalid API key · Please run /login","session_id":"session-1"}`,
			want: []string{"API status 401)"},
		},
		{
			name: "expired after a retry",
			stream: []string{
				`{"type":"system","subtype":"api_retry","attempt":1,"max_retries":3,"error_status":401,"session_id":"session-1"}`,
			},
			result: `{"type":"result","subtype":"success","is_error":true,"api_error_status":401,` +
				`"result":"API Error: 401 OAuth token has expired","session_id":"session-1"}`,
			want: []string{"API status 401, login expired"},
		},
		{
			name: "refused access",
			result: `{"type":"result","subtype":"success","is_error":true,"api_error_status":403,` +
				`"result":"API Error: 403 ` + secret + `","session_id":"session-1"}`,
			want:    []string{"API status 403", "refused access", "claude auth login"},
			without: []string{"outside the sandbox"},
		},
		{
			name: "not logged in",
			result: `{"type":"result","subtype":"success","is_error":true,"api_error_status":null,` +
				`"result":"Not logged in · Please run /login","session_id":"session-1"}`,
			want:    []string{loginError},
			without: []string{"API status"},
		},
		{
			name: "invalid key without a status",
			result: `{"type":"result","subtype":"success","is_error":true,` +
				`"result":"Invalid API key · Please run /login","session_id":"session-1"}`,
			want:    []string{loginError},
			without: []string{"API status"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			turn, _ := observeStream(t, append(test.stream, test.result)...)
			err := turn.outcome(nil)
			if err == nil {
				t.Fatal("outcome = nil, want an authentication error")
			}

			message := err.Error()
			for _, want := range test.want {
				if !strings.Contains(message, want) {
					t.Errorf("error %q lacks %q", message, want)
				}
			}
			unwanted := []string{secret, "OAuth token has"}
			unwanted = append(unwanted, test.without...)
			for _, unwanted := range unwanted {
				if strings.Contains(message, unwanted) {
					t.Errorf("error %q contains %q", message, unwanted)
				}
			}
		})
	}
}

func TestClaudeCodeUsesTheFinalCauseRatherThanLoginWords(t *testing.T) {
	const task = `{"type":"user","message":{"content":"Check src/login.go and the not logged in message."},"session_id":"session-1"}`
	const earlierLogin = `{"type":"assistant","error":"authentication_failed","message":{"content":[{"type":"text","text":"OAuth token has expired"}]},"session_id":"session-1"}`
	for _, test := range []struct {
		name, result, want string
	}{
		{
			name:   "path in turn limit",
			result: `{"type":"result","subtype":"error_max_turns","is_error":true,"result":"Stopped while editing src/login.go."}`,
			want:   "maximum number of turns",
		},
		{
			name:   "turn limit with retained status",
			result: `{"type":"result","subtype":"error_max_turns","is_error":true,"api_error_status":401,"result":"Not logged in"}`,
			want:   "maximum number of turns",
		},
		{
			name:   "incidental path in execution error",
			result: `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"Could not open src/login.go."}`,
			want:   "could not complete the request",
		},
		{
			name:   "quoted login message in execution error",
			result: `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"Unexpected test output: Not logged in · Please run /login"}`,
			want:   "could not complete the request",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			lines := []string{task, test.result}
			if strings.Contains(test.want, "maximum number of turns") {
				lines = []string{task, earlierLogin, test.result}
			}
			turn, _ := observeStream(t, lines...)
			err := turn.outcome(nil)
			if err == nil || !strings.Contains(err.Error(), test.want) || strings.Contains(err.Error(), "claude auth login") || turn.loginRejected() {
				t.Fatalf("outcome = %v, loginRejected = %t; want %q", err, turn.loginRejected(), test.want)
			}
		})
	}
}

func TestClaudeCodeRetriesOnlyAnUnworkedTurnAfterARejectedLogin(t *testing.T) {
	const expired = `{"type":"result","subtype":"success","is_error":true,"api_error_status":401,` +
		`"result":"API Error: 401 OAuth token has expired","session_id":"session-1"}`
	tests := []struct {
		name      string
		stream    []string
		rejected  bool
		retrySafe bool
	}{
		{name: "rejected before any work", stream: []string{expired}, rejected: true, retrySafe: true},
		{
			name: "rejected after a tool call",
			stream: []string{
				`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_1","name":"Read","input":{"file_path":"a.txt"}}]},"session_id":"session-1"}`,
				expired,
			},
			rejected: true,
		},
		{
			name: "rejected after streamed text",
			stream: []string{
				`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"Looking"}},"session_id":"session-1"}`,
				expired,
			},
			rejected: true,
		},
		{
			name:      "refused access",
			stream:    []string{`{"type":"result","subtype":"success","is_error":true,"api_error_status":403,"result":"API Error: 403","session_id":"session-1"}`},
			retrySafe: true,
		},
		{
			name:      "completed",
			stream:    []string{`{"type":"result","subtype":"success","is_error":false,"result":"Done.","session_id":"session-1"}`},
			retrySafe: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			turn, _ := observeStream(t, test.stream...)
			if turn.loginRejected() != test.rejected || turn.retrySafe() != test.retrySafe {
				t.Errorf("loginRejected = %v, retrySafe = %v; want %v, %v",
					turn.loginRejected(), turn.retrySafe(), test.rejected, test.retrySafe)
			}
		})
	}
}

// The structured fields below follow Claude Code's documented stream-json
// messages; no rejected login was recorded from a live provider.
func TestClaudeCodeKeepsARejectedLoginThroughAResultWithoutAStatus(t *testing.T) {
	const (
		retried    = `{"type":"system","subtype":"api_retry","attempt":1,"max_retries":3,"error_status":401,"error":"authentication_failed","session_id":"session-1"}`
		retried429 = `{"type":"system","subtype":"api_retry","attempt":2,"max_retries":3,"error_status":429,"error":"rate_limit","session_id":"session-1"}`
		bare401    = `{"type":"system","subtype":"api_retry","attempt":1,"max_retries":3,"error_status":401,"session_id":"session-1"}`
		gaveUp     = `{"type":"assistant","error":"authentication_failed","message":{"content":[{"type":"text","text":"API Error: 401 OAuth token has expired sk-ant-fixture-secret"}]},"session_id":"session-1"}`
		gaveUp429  = `{"type":"assistant","error":"rate_limit","message":{"content":[]},"session_id":"session-1"}`
		recovered  = `{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg_1"}},"session_id":"session-1"}`
		generic    = `{"type":"result","subtype":"success","is_error":true,"api_error_status":null,"result":"Execution error","session_id":"session-1"}`
		execution  = `{"type":"result","subtype":"error_during_execution","is_error":true,"session_id":"session-1"}`
		overload   = `{"type":"result","subtype":"success","is_error":true,"api_error_status":529,"result":"API Error: Overloaded, see /login","session_id":"session-1"}`
		maxTurns   = `{"type":"result","subtype":"error_max_turns","is_error":true,"session_id":"session-1"}`
		budget     = `{"type":"result","subtype":"error_max_budget_usd","is_error":true,"session_id":"session-1"}`
		toolText   = `{"type":"user","error":"authentication_failed","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"Not logged in, token expired, run /login"}]},"session_id":"session-1"}`
		modelText  = `{"type":"assistant","message":{"content":[{"type":"text","text":"authentication_failed: token expired"}]},"session_id":"session-1"}`
	)
	const expired = "API status 401, login expired"
	for _, test := range []struct {
		name     string
		stream   []string
		want     string
		rejected bool
	}{
		{name: "interleaved request failures", stream: []string{retried, retried, gaveUp, gaveUp, generic}, want: expired, rejected: true},
		{name: "another request streams after giving up", stream: []string{retried, gaveUp, recovered, generic}, want: expired, rejected: true},
		{name: "execution error", stream: []string{retried, gaveUp, execution}, want: expired, rejected: true},
		{name: "gave up without a status", stream: []string{gaveUp, generic}, want: "(login expired)"},
		{name: "retries only", stream: []string{retried, retried, generic}, want: "(API status 401)", rejected: true},
		{name: "after a lost connection", stream: []string{apiRetry, gaveUp, generic}, want: "(login expired)"},
		{name: "connection lost later", stream: []string{gaveUp, apiRetry, droppedResult}},
		{name: "status without a category", stream: []string{bare401, generic}},
		{name: "recovered retry", stream: []string{retried, recovered, generic}},
		{name: "later rate limit retry", stream: []string{retried, retried429, generic}},
		{name: "later rate limit error", stream: []string{gaveUp, gaveUp429, generic}},
		{name: "later provider status", stream: []string{retried, gaveUp, overload}},
		{name: "later turn limit", stream: []string{retried, gaveUp, maxTurns}},
		{name: "later budget limit", stream: []string{retried, gaveUp, budget}},
		{name: "text of a tool and the model", stream: []string{toolText, modelText, generic}},
		{name: "later success", stream: []string{retried, gaveUp, successfulTurn}},
	} {
		t.Run(test.name, func(t *testing.T) {
			turn, _ := observeStream(t, test.stream...)
			var message string
			if err := turn.outcome(nil); err != nil {
				message = err.Error()
			}
			if test.name == "later success" {
				if message != "" || turn.loginRejected() {
					t.Fatalf("outcome = %q, loginRejected = %v; want a success", message, turn.loginRejected())
				}
				return
			}
			if message == "" {
				t.Fatal("outcome = nil, want an error")
			}
			if test.want == "" {
				if strings.Contains(message, "authentication") {
					t.Errorf("error %q claims a failed login", message)
				}
			} else if !strings.Contains(message, "authentication failed") || !strings.Contains(message, test.want) ||
				!strings.Contains(message, "claude auth login") {
				t.Errorf("error %q lacks the failed login %q or its remedy", message, test.want)
			}
			if strings.Contains(message, "sk-ant") {
				t.Errorf("error %q passes on the provider's text", message)
			}
			if turn.loginRejected() != test.rejected {
				t.Errorf("loginRejected = %v, want %v", turn.loginRejected(), test.rejected)
			}
		})
	}
}

func TestClaudeCodeNamesARejectedLoginWhenTheResultIsMissing(t *testing.T) {
	const retried = `{"type":"system","subtype":"api_retry","attempt":1,"max_retries":3,"error_status":401,"error":"authentication_failed","session_id":"session-1"}`
	turn, _ := observeStream(t, retried)

	err := turn.outcome(nil)
	if !errors.Is(err, errMissingResult) || !strings.Contains(err.Error(), "authentication failed (API status 401)") ||
		turn.loginRejected() {
		t.Fatalf("outcome = %v, loginRejected = %v", err, turn.loginRejected())
	}

	turn.writerPrompted = true
	err = turn.writerStreamError(nil)
	if !errors.Is(err, errMissingResult) || !errors.Is(err, worker.ErrUncertainWrite) ||
		!strings.Contains(err.Error(), "authentication failed (API status 401)") {
		t.Fatalf("writer stream error = %v", err)
	}
}

func TestClaudeCodeForgetsARejectedLoginOfAnEarlierTurn(t *testing.T) {
	const gaveUp = `{"type":"assistant","error":"authentication_failed","message":{"content":[{"type":"text","text":"OAuth token has expired"}]},"session_id":"session-1"}`
	const generic = `{"type":"result","subtype":"success","is_error":true,"result":"Execution error","session_id":"session-1"}`
	turn, _ := observeStream(t, gaveUp, generic)
	turn.nextTurn()

	if err := turn.outcome(nil); !errors.Is(err, errMissingResult) || strings.Contains(err.Error(), "authentication") {
		t.Fatalf("outcome without a second result = %v", err)
	}

	var event streamEvent
	if err := json.Unmarshal([]byte(generic), &event); err != nil {
		t.Fatal(err)
	}
	turn.observe(event)
	if err := turn.outcome(nil); err == nil || strings.Contains(err.Error(), "authentication") || turn.loginRejected() {
		t.Fatalf("outcome of the second turn = %v", err)
	}
}
