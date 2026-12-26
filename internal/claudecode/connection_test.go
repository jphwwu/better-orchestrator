package claudecode

import (
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestClaudeCodeWriterDisconnectAfterDispatch(t *testing.T) {
	for _, test := range []struct {
		name      string
		lines     []string
		uncertain bool
	}{
		{"policy check", []string{sendNowHandshake, sendNowInit}, false},
		{"before turn init", []string{sendNowHandshake, sendNowInit, sendNowChecked}, true},
		{"before result", []string{sendNowHandshake, sendNowInit, sendNowChecked, sendNowInit, replyDelta}, true},
		{"reported failure", []string{sendNowHandshake, sendNowInit, sendNowChecked, sendNowInit, droppedResult}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			session := Session{id: "session-1", role: worker.Writing}
			stream, childInput, err := newControlStream(t.Context(), &exec.Cmd{})
			if err != nil {
				t.Fatal(err)
			}
			defer stream.close()
			defer childInput.Close()
			turn, _ := observeStream(t)
			readErr := session.readWritingTurn(streamLines(test.lines), turn, stream, "task", func() error { return nil })
			err = turn.writerStreamError(readErr)
			if err == nil {
				err = turn.outcome(nil)
			}
			if err == nil || errors.Is(err, worker.ErrUncertainWrite) != test.uncertain {
				t.Fatalf("outcome = %v, want uncertainty %t", err, test.uncertain)
			}
			if readErr != nil && !errors.Is(err, readErr) {
				t.Fatalf("lost stream error %v in %v", readErr, err)
			}
		})
	}
}

// The stream lines below are what Claude Code 2.1.332 printed in stream-json
// mode when a scripted provider reset every connection.
const (
	apiRetry       = `{"type":"system","subtype":"api_retry","attempt":1,"max_retries":3,"retry_delay_ms":605,"error_status":null,"error":"unknown","session_id":"session-1"}`
	droppedResult  = `{"type":"result","subtype":"success","is_error":true,"api_error_status":null,"result":"API Error: Connection dropped (ECONNRESET). Check the gateway set in ANTHROPIC_BASE_URL, then try again.","session_id":"session-1"}`
	replyDelta     = `{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"Back online."}},"session_id":"session-1"}`
	successfulTurn = `{"type":"result","subtype":"success","is_error":false,"result":"Back online.","session_id":"session-1"}`
)

func observeStream(t *testing.T, lines ...string) (*turnUpdates, []string) {
	t.Helper()
	var activities []string
	turn := &turnUpdates{
		id: "session-1",
		tool: func(update runtime.ToolUpdate) {
			if update.Activity != "" {
				activities = append(activities, update.Activity)
			}
		},
		reply: func(string) {},
	}
	for _, line := range lines {
		var event streamEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		turn.observe(event)
	}

	return turn, activities
}

func TestClaudeCodeShowsItsReconnectAttemptsAndNamesTheLostConnection(t *testing.T) {
	turn, activities := observeStream(t, apiRetry, droppedResult)

	if len(activities) != 1 || activities[0] != "Reconnecting to the model provider (1/3)" {
		t.Fatalf("activities = %q", activities)
	}
	if err := turn.outcome(nil); err == nil || !strings.Contains(err.Error(), "Claude Code lost the connection to the model provider after its retries") {
		t.Fatalf("outcome = %v", err)
	}
}

func TestClaudeCodeWorkerReturnsToWorkingWhenTheProviderAnswersAgain(t *testing.T) {
	turn, activities := observeStream(t, apiRetry, replyDelta, successfulTurn)

	want := []string{"Reconnecting to the model provider (1/3)", "working"}
	if strings.Join(activities, "|") != strings.Join(want, "|") {
		t.Fatalf("activities = %q, want %q", activities, want)
	}
	if err := turn.outcome(nil); err != nil {
		t.Fatalf("outcome = %v", err)
	}
}

func TestClaudeCodeReportsEveryStreamEventAsARuntimeEvent(t *testing.T) {
	var events int
	turn := &turnUpdates{id: "session-1", tool: func(runtime.ToolUpdate) {}, reply: func(string) {}, observeEvent: func() { events++ }}
	// A subagent's event changes nothing the worker shows, and it still
	// proves that Claude Code is working.
	subagentDelta := `{"type":"stream_event","parent_tool_use_id":"toolu_1","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"x"}},"session_id":"session-1"}`
	for _, line := range []string{subagentDelta, replyDelta, successfulTurn} {
		var event streamEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		turn.observe(event)
	}

	if events != 3 {
		t.Fatalf("runtime events = %d, want 3", events)
	}
}

func TestClaudeCodeDoesNotBlameARecoveredConnectionDropForALaterFailure(t *testing.T) {
	maxTurns := `{"type":"result","subtype":"error_max_turns","is_error":true,"api_error_status":null,"result":"Reached max turns","session_id":"session-1"}`
	turn, _ := observeStream(t, apiRetry, replyDelta, maxTurns)

	err := turn.outcome(nil)
	if err == nil || !strings.Contains(err.Error(), "maximum number of turns") {
		t.Fatalf("outcome = %v", err)
	}
}

func TestClaudeCodeStillNamesAConnectionThatNeverRecovered(t *testing.T) {
	turn, _ := observeStream(t, apiRetry, apiRetry, droppedResult)

	if err := turn.outcome(nil); err == nil || !strings.Contains(err.Error(), "lost the connection") {
		t.Fatalf("outcome = %v", err)
	}
}

func TestClaudeCodeKeepsAProviderErrorAfterAReconnectApartFromALostConnection(t *testing.T) {
	overloaded := `{"type":"result","subtype":"success","is_error":true,"api_error_status":529,"result":"API Error: Overloaded.","session_id":"session-1"}`
	turn, _ := observeStream(t, apiRetry, overloaded)

	if err := turn.outcome(nil); err == nil || strings.Contains(err.Error(), "lost the connection") {
		t.Fatalf("outcome = %v", err)
	}
}
