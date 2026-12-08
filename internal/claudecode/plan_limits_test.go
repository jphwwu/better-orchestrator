package claudecode

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// rate_limit_info is from the approved Claude Code 2.1.337 probe recorded in
// issue 06. The stream envelope uses the session ID of the test turn.
const recordedPlanLimits = `{"type":"rate_limit_event","session_id":"session-1","rate_limit_info":{"status":"allowed_warning","resetsAt":1796659200,"rateLimitType":"seven_day","utilization":0.76,"overageStatus":"rejected","overageDisabledReason":"org_level_disabled","isUsingOverage":false,"surpassedThreshold":0.75,"unifiedWindows":{"seven_day":{"utilization":0.76,"resetsAt":1796659200,"status":"allowed_warning","surpassedThreshold":0.75}},"overageEnabled":false}}`

func TestClaudePlanLimitsInVerifiedTurns(t *testing.T) {
	const readOnlyInit = `{"type":"system","subtype":"init","session_id":"session-1","permissionMode":"plan","tools":["Glob","Grep","Read"],"mcp_servers":[]}`
	const writingInit = `{"type":"system","subtype":"init","session_id":"session-1","permissionMode":"acceptEdits","tools":["Bash","Edit","Glob","Grep","Read","Write"],"mcp_servers":[]}`
	const handshake = `{"type":"control_response","response":{"request_id":"initialize","subtype":"success"}}`
	const checked = `{"type":"result","subtype":"success","session_id":"session-1","num_turns":0}`

	for _, mode := range []string{"read-only", "writing"} {
		t.Run(mode, func(t *testing.T) {
			session := Session{id: "session-1"}
			var snapshots []PlanLimits
			turn := turnUpdates{observePlanLimits: func(limits PlanLimits) {
				snapshots = append(snapshots, limits)
			}}

			// A line arriving before turn verification must not become a snapshot.
			lines := []string{recordedPlanLimits, readOnlyInit, recordedPlanLimits, successfulTurn}
			if mode == "writing" {
				lines = []string{handshake, writingInit, recordedPlanLimits, checked, writingInit, recordedPlanLimits, successfulTurn}
				stream, childInput, err := newControlStream(t.Context(), &exec.Cmd{})
				if err != nil {
					t.Fatal(err)
				}
				defer stream.close()
				defer childInput.Close()

				if err := session.readWritingTurn(streamLines(lines), &turn, stream, "test task", func() error { return nil }); err != nil {
					t.Fatal(err)
				}
			} else if err := session.readTurn(streamLines(lines), &turn); err != nil {
				t.Fatal(err)
			}

			if len(snapshots) != 1 || len(snapshots[0]) != 1 {
				t.Fatalf("want exactly one snapshot of one window, got %v", snapshots)
			}

			window := snapshots[0][SevenDay]
			if window.Status != AllowedWarning || window.ResetsAt != 1796659200 || window.Utilization == nil || *window.Utilization != 0.76 {
				t.Fatalf("seven-day window = %+v", window)
			}
		})
	}
}

func TestClaudePlanLimitsHandleMissingAndPartialEvents(t *testing.T) {
	// A window inherits a reset time only while it lies ahead, so a fixed
	// timestamp would fail this test from that moment on.
	upcomingReset := time.Now().Add(24 * time.Hour).Unix()

	for _, test := range []struct {
		name string
		line string
		want PlanLimits
	}{
		{name: "missing", line: successfulTurn},
		{name: "malformed limit info", line: `{"type":"rate_limit_event","rate_limit_info":"invalid"}`},
		{
			name: "partial rejected window with past reset",
			line: `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1,"rateLimitType":"seven_day"}}`,
			want: PlanLimits{SevenDay: {Status: Rejected, ResetsAt: 1}},
		},
		{
			name: "two windows with zero utilization",
			line: fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed_warning","rateLimitType":"seven_day","utilization":0.76,"unifiedWindows":{"five_hour":{"utilization":0,"status":"allowed"},"seven_day":{"resetsAt":%d}}}}`, upcomingReset),
			want: PlanLimits{
				FiveHour: {Status: Allowed, Utilization: new(float64)},
				SevenDay: {Status: AllowedWarning, ResetsAt: upcomingReset, Utilization: percent(0.76)},
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var event streamEvent
			if err := json.Unmarshal([]byte(test.line), &event); err != nil {
				t.Fatal(err)
			}

			var got PlanLimits
			turn := turnUpdates{observePlanLimits: func(limits PlanLimits) { got = limits }}
			turn.observe(event)
			if len(got) != len(test.want) {
				t.Fatalf("got %v, want %v", got, test.want)
			}

			for kind, want := range test.want {
				window := got[kind]
				if window.Status != want.Status || window.ResetsAt != want.ResetsAt ||
					(window.Utilization == nil) != (want.Utilization == nil) ||
					(window.Utilization != nil && *window.Utilization != *want.Utilization) {
					t.Errorf("%s window = %+v, want %+v", kind, window, want)
				}
			}
		})
	}
}

func TestClaudePlanLimitsRequireFirstPartySubscriptionAuth(t *testing.T) {
	for _, test := range []struct {
		name   string
		status string
		env    []string
		want   bool
	}{
		{name: "claude.ai", status: `{"loggedIn":true,"apiProvider":"firstParty","authMethod":"claude.ai"}`, want: true},
		{name: "API key", status: `{"loggedIn":true,"apiProvider":"firstParty","authMethod":"api_key"}`},
		{name: "console", status: `{"loggedIn":true,"apiProvider":"firstParty","authMethod":"console"}`},
		{name: "Bedrock", status: `{"loggedIn":true,"apiProvider":"bedrock","authMethod":"claude.ai"}`},
		{name: "Vertex", status: `{"loggedIn":true,"apiProvider":"vertex","authMethod":"claude.ai"}`},
		{name: "Foundry", status: `{"loggedIn":true,"apiProvider":"foundry","authMethod":"claude.ai"}`},
		{name: "unknown auth", status: `{"loggedIn":true,"apiProvider":"firstParty"}`},
		{name: "key override", status: `{"loggedIn":true,"apiProvider":"firstParty","authMethod":"claude.ai"}`, env: []string{"ANTHROPIC_API_KEY=fixture"}},
		{name: "custom endpoint", status: `{"loggedIn":true,"apiProvider":"firstParty","authMethod":"claude.ai"}`, env: []string{"ANTHROPIC_BASE_URL=https://example.test"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var status authStatus
			if err := json.Unmarshal([]byte(test.status), &status); err != nil {
				t.Fatal(err)
			}

			if got := status.subscription(test.env); got != test.want {
				t.Errorf("subscription = %t, want %t", got, test.want)
			}
		})
	}
}

func streamLines(lines []string) *bufio.Scanner {
	return bufio.NewScanner(strings.NewReader(strings.Join(lines, "\n")))
}

func percent(value float64) *float64 { return &value }

func TestPlanLimitFallbackKeepsOnlyAFutureResetTime(t *testing.T) {
	past := time.Now().Add(-time.Hour).Unix()
	future := time.Now().Add(time.Hour).Unix()

	update := RateLimitWindow{Status: Allowed}
	got := update.WithFallback(RateLimitWindow{Status: AllowedWarning, ResetsAt: past, Utilization: percent(0.4)})
	if got.ResetsAt != 0 {
		t.Errorf("a past reset time was inherited: %d", got.ResetsAt)
	}
	if got.Utilization == nil || *got.Utilization != 0.4 {
		t.Errorf("the rest of the fallback was lost: %+v", got)
	}

	got = update.WithFallback(RateLimitWindow{ResetsAt: future})
	if got.ResetsAt != future {
		t.Errorf("a future reset time was not inherited: %d", got.ResetsAt)
	}
}
