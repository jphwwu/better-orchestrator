package opencode

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestOpenCodeDisconnectWarnsOnlyWriters(t *testing.T) {
	for _, writing := range []bool{false, true} {
		reader, input, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		defer input.Close()
		session := &Session{context: t.Context(), input: input, updates: make(chan message), private: writing}
		close(session.updates)
		_, err = session.Run(t.Context(), "task", nil, nil)
		if !errors.Is(err, errACPDisconnected) || errors.Is(err, worker.ErrUncertainWrite) != writing {
			t.Fatalf("writing=%t: disconnect = %v", writing, err)
		}
		if writing && (strings.Contains(err.Error(), "retry the request") || !strings.Contains(err.Error(), worker.UncertainWriteNote)) {
			t.Fatalf("unsafe writer guidance: %v", err)
		}
	}
}

// The retry notices and the final error below are the messages OpenCode
// 2.4.1 sent when a scripted provider reset every connection.
const (
	retryNotice      = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-1","update":{"sessionUpdate":"session_info_update","_meta":{"opencode/retry":{"attempt":2,"nextRetryAt":"2026-11-30T17:37:53.354Z","error":{"type":"provider.transport","message":"ECONNRESET: The socket connection was closed unexpectedly. For more information, pass ` + "`verbose: true`" + ` in the second argument to fetch()"}}}}}}`
	retryCleared     = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-1","update":{"sessionUpdate":"session_info_update","_meta":{"opencode/retry":null}}}}`
	transportFailure = `{"jsonrpc":"2.0","id":1,"error":{"code":-32603,"message":"Internal error: ECONNRESET: The socket connection was closed unexpectedly.","data":{"service":"session","errorName":"provider.transport"}}}`
	replyChunk       = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Back online."}}}}`
	endTurn          = `{"jsonrpc":"2.0","id":1,"result":{"stopReason":"end_turn"}}`
)

// runScriptedPrompt answers the session's prompt with the given ACP lines and
// returns the reply, the error and every activity the worker showed.
func runScriptedPrompt(t *testing.T, configure func(*Session), lines ...string) (reply string, activities []string, err error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)

	script := "IFS= read -r prompt\n"
	for _, line := range lines {
		script += "printf '%s\\n' '" + strings.ReplaceAll(line, "'", `'\''`) + "'\n"
	}
	script += "IFS= read -r rest\n"
	session, startErr := startProcess(ctx, exec.CommandContext(ctx, "/bin/sh", "-c", script), t.TempDir())
	if startErr != nil {
		t.Fatal(startErr)
	}
	t.Cleanup(session.Close)
	session.sessionID = "session-1"
	if configure != nil {
		configure(session)
	}

	observeTool := func(update runtime.ToolUpdate) {
		if update.Activity != "" {
			activities = append(activities, update.Activity)
		}
	}
	reply, err = session.Run(ctx, "Review the README.", observeTool, func(string) {})
	return reply, activities, err
}

func TestOpenCodeShowsItsReconnectAttemptsAndNamesTheLostConnection(t *testing.T) {
	_, activities, err := runScriptedPrompt(t, nil, retryNotice, retryCleared, transportFailure)

	if len(activities) != 1 || activities[0] != "Reconnecting to the model provider (attempt 2)" {
		t.Fatalf("activities = %q", activities)
	}
	if err == nil || !strings.Contains(err.Error(), "OpenCode lost the connection to the model provider after its retries") {
		t.Fatalf("error = %v", err)
	}
}

// OpenCode streams the model's reasoning as agent_thought_chunk.
const thoughtChunk = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-1","update":{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"Thinking about the README."}}}}`

func TestOpenCodeReportsEveryMessageAsARuntimeEvent(t *testing.T) {
	var events int
	runScriptedPrompt(t, func(s *Session) { s.ObserveEvent = func() { events++ } },
		thoughtChunk, replyChunk, endTurn)

	// The reasoning chunk, the reply chunk and the prompt's answer.
	if events != 3 {
		t.Fatalf("runtime events = %d, want 3", events)
	}
}

func TestOpenCodeGroupsThinkingChunksAroundToolCalls(t *testing.T) {
	var updates []runtime.ThinkingUpdate
	_, _, err := runScriptedPrompt(t, func(s *Session) {
		s.ObserveThinking = func(update runtime.ThinkingUpdate) { updates = append(updates, update) }
	}, thoughtChunk, thoughtChunk,
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-1","update":{"sessionUpdate":"tool_call","toolCallId":"read","kind":"read"}}}`,
		thoughtChunk, endTurn)
	if err != nil {
		t.Fatal(err)
	}

	if len(updates) != 5 || updates[0].Delta != "Thinking about the README." || updates[1] != updates[0] ||
		updates[2].ItemID != updates[0].ItemID || !updates[2].Done ||
		updates[3].ItemID == updates[0].ItemID || updates[3].Delta != updates[0].Delta ||
		updates[4].ItemID != updates[3].ItemID || !updates[4].Done {
		t.Fatalf("thinking updates = %+v", updates)
	}
}

func TestOpenCodeGroupsThinkingChunksWithTheSameMessageID(t *testing.T) {
	var updates []runtime.ThinkingUpdate
	_, _, err := runScriptedPrompt(t, func(s *Session) {
		s.ObserveThinking = func(update runtime.ThinkingUpdate) { updates = append(updates, update) }
	}, acpThinkingChunk("a", "One"), acpThinkingChunk("a", "Two"), acpThinkingChunk("b", "Three"), endTurn)
	if err != nil {
		t.Fatal(err)
	}

	if len(updates) != 5 || updates[0].ItemID != updates[1].ItemID ||
		updates[2].ItemID != updates[0].ItemID || !updates[2].Done ||
		updates[3].ItemID == updates[0].ItemID || updates[3].Delta != "Three" ||
		updates[4].ItemID != updates[3].ItemID || !updates[4].Done {
		t.Fatalf("thinking updates = %+v", updates)
	}
}

func TestOpenCodeStartsANewThinkingBlockWhenAToolSplitsTheSameMessageID(t *testing.T) {
	var updates []runtime.ThinkingUpdate
	_, _, err := runScriptedPrompt(t, func(s *Session) {
		s.ObserveThinking = func(update runtime.ThinkingUpdate) { updates = append(updates, update) }
	}, acpThinkingChunk("shared", "Before the tool"),
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-1","update":{"sessionUpdate":"tool_call","toolCallId":"read","kind":"read"}}}`,
		acpThinkingChunk("shared", "After the tool"), endTurn)
	if err != nil {
		t.Fatal(err)
	}

	if len(updates) != 4 {
		t.Fatalf("thinking updates = %+v, want two starts and two finishes", updates)
	}
	first, firstEnd, second, secondEnd := updates[0], updates[1], updates[2], updates[3]
	if first.TurnID != second.TurnID || first.ItemID == second.ItemID ||
		first.Delta != "Before the tool" || second.Delta != "After the tool" ||
		firstEnd.ItemID != first.ItemID || !firstEnd.Done || secondEnd.ItemID != second.ItemID || !secondEnd.Done {
		t.Fatalf("thinking updates = %+v, want a distinct block on either side of the tool call", updates)
	}
}

func acpThinkingChunk(messageID, text string) string {
	return `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-1","update":` +
		`{"sessionUpdate":"agent_thought_chunk","messageId":"` + messageID + `","content":{"type":"text","text":"` + text + `"}}}}`
}

func TestOpenCodeWorkerReturnsToWorkingWhenTheProviderAnswersAgain(t *testing.T) {
	reply, activities, err := runScriptedPrompt(t, nil, retryNotice, retryCleared, replyChunk, endTurn)

	if err != nil || reply != "Back online." {
		t.Fatalf("reply = %q, err = %v", reply, err)
	}
	want := []string{"Reconnecting to the model provider (attempt 2)", "working"}
	if strings.Join(activities, "|") != strings.Join(want, "|") {
		t.Fatalf("activities = %q, want %q", activities, want)
	}
}
