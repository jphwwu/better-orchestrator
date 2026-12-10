//go:build darwin

package opencode

import (
	"bytes"
	"encoding/json"
	"log"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

// A resume the adapter sends after an interrupted turn is a line of the
// service log, with its worker, request and number of tool results, and so
// is the first event after it: with both, a stall shows whether the resume
// went out and whether OpenCode answered it.
func TestResumeAfterAnInterruptedTurnIsLoggedWithTheFirstEventAfterIt(t *testing.T) {
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })

	s := &Session{
		updates: make(chan message, 3), context: t.Context(), sessionID: "ses_1",
		logLabel: "worker w-1, request r-1",
	}
	turn := &turnUpdates{
		tool: func(runtime.ToolUpdate) {}, reply: func(string) {}, callbackIDs: map[string]bool{},
	}
	s.logResumeSent(3)
	s.updates <- message{JSONRPC: "2.0", Method: "session/update", Params: json.RawMessage(
		`{"sessionId":"ses_1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"ok"}}}`)}
	s.updates <- message{JSONRPC: "2.0", Method: "session/update", Params: json.RawMessage(
		`{"sessionId":"ses_1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"more"}}}`)}
	s.updates <- message{JSONRPC: "2.0", ID: json.RawMessage("7"), Result: json.RawMessage(`{"stopReason":"end_turn"}`)}

	var result struct{ StopReason string }
	if err := s.await(t.Context(), "session/prompt", "", []byte("7"), &result, turn); err != nil {
		t.Fatal(err)
	}

	lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("want two log lines, got %q", logged.String())
	}
	if !strings.Contains(lines[0], "worker w-1, request r-1: OpenCode resume sent after an interrupted turn: 3 tool results, session ses_1") {
		t.Errorf("resume line = %q", lines[0])
	}
	if !strings.Contains(lines[1], "worker w-1, request r-1: first OpenCode event after the resume: session/update agent_message_chunk") {
		t.Errorf("first event line = %q", lines[1])
	}
}

func TestOnlyTheFirstEventAfterEachResumeIsLogged(t *testing.T) {
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })

	s := &Session{updates: make(chan message, 2), context: t.Context(), logLabel: "worker w-1, request r-1"}
	turn := &turnUpdates{tool: func(runtime.ToolUpdate) {}, reply: func(string) {}, callbackIDs: map[string]bool{}}
	for range 2 {
		s.logResumeSent(1)
		s.updates <- message{JSONRPC: "2.0", ID: json.RawMessage("7"), Result: json.RawMessage(`{"stopReason":"end_turn"}`)}
		var result struct{ StopReason string }
		if err := s.await(t.Context(), "session/prompt", "", []byte("7"), &result, turn); err != nil {
			t.Fatal(err)
		}
	}

	if got := strings.Count(logged.String(), "first OpenCode event after the resume"); got != 2 {
		t.Fatalf("want one first-event line per resume, got %d in %q", got, logged.String())
	}
}
