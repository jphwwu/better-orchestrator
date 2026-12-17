package copilot

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// historyTurn is a turn whose history, in order, is collected in log: messages
// as "message: text", removals as "remove: text", tool calls as "tool: ID".
func historyTurn(log *[]string) *turn {
	items := map[string]string{}
	return &turn{
		session: &Session{sessionID: "s"}, id: "request", steps: steps{calls: map[string]*step{}},
		req: worker.Request{
			ObserveThinking: func(update runtime.ThinkingUpdate) {
				switch {
				case update.Message && update.Remove:
					*log = append(*log, "remove: "+items[update.ItemID])
				case update.Message:
					items[update.ItemID] = *update.Text
					*log = append(*log, "message: "+*update.Text)
				}
			},
			ObserveTool: func(update runtime.ToolUpdate) {
				if update.Status == "running" {
					*log = append(*log, "tool: "+update.ItemID)
				}
			},
		},
	}
}

func toolCall(t *testing.T, turn *turn, id string) {
	t.Helper()
	raw, err := json.Marshal(object{"sessionId": "s", "update": object{
		"sessionUpdate": "tool_call", "toolCallId": id, "title": "Read", "kind": "read", "status": "in_progress",
	}})
	if err != nil {
		t.Fatal(err)
	}
	turn.update(raw)
}

func TestCopilotRecordsEarlierMessagesBetweenTheToolCalls(t *testing.T) {
	var log []string
	turn := historyTurn(&log)
	chunk(t, turn, "1", "I'll check the README.")
	toolCall(t, turn, "a")
	chunk(t, turn, "2", "Now the tests.")
	toolCall(t, turn, "b")
	chunk(t, turn, "3", "The result ")
	chunk(t, turn, "3", "is DONE.")
	want := []string{"message: I'll check the README.", "tool: a", "message: Now the tests.", "tool: b"}
	if got := turn.reply(); got != "The result is DONE." || !slices.Equal(log, want) {
		t.Fatalf("reply %q, history %q; want the final message as the reply and %q", got, log, want)
	}
	turn.removeReplyFromHistory()
	if !slices.Equal(log, want) {
		t.Errorf("history = %q after the turn; want the reply not in it", log)
	}
}

// A message ends with its prompt when a message sent now follows it, and a
// tool call after the same message ID starts a message of its own.
func TestCopilotRecordsAMessageBeforeThePromptOfASentNowMessage(t *testing.T) {
	var log []string
	turn := historyTurn(&log)
	chunk(t, turn, "1", "First turn done.")
	turn.endMessage()
	chunk(t, turn, "1", "Answer: Second question.")
	if !slices.Equal(log, []string{"message: First turn done."}) || turn.reply() != "Answer: Second question." {
		t.Fatalf("history %q, reply %q", log, turn.reply())
	}
}

// A last message without text leaves the one before it as the reply, which
// the history does not repeat.
func TestCopilotDoesNotRepeatTheReplyInTheHistory(t *testing.T) {
	var log []string
	turn := historyTurn(&log)
	chunk(t, turn, "1", "The result is DONE.")
	toolCall(t, turn, "a")
	chunk(t, turn, "2", " \n")
	turn.removeReplyFromHistory()
	want := []string{"message: The result is DONE.", "tool: a", "remove: The result is DONE."}
	if got := turn.reply(); got != "The result is DONE." || !slices.Equal(log, want) {
		t.Fatalf("reply %q, history %q; want %q", got, log, want)
	}
}

func TestCopilotRecordsNoMessagesWithoutAHistoryObserver(t *testing.T) {
	turn := &turn{session: &Session{sessionID: "s"}, steps: steps{calls: map[string]*step{}}}
	chunk(t, turn, "1", "One.")
	toolCall(t, turn, "a")
	chunk(t, turn, "2", "Two.")
	turn.removeReplyFromHistory()
	if got := turn.reply(); got != "Two." {
		t.Fatalf("reply = %q", got)
	}
}
