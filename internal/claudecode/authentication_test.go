package claudecode

import (
	"strings"
	"testing"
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
