package codex

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

// observeForHistory feeds events to a turn and returns what it handed the
// request's history, in order: messages as "message: text", and each command
// (item IDs starting with "c") as "tool: ID" when it first shows, and the
// messages removed again as "remove: text" once the turn ended. reply is the
// turn's reply at the end.
func observeForHistory(t *testing.T, thinking bool, events ...[2]string) (reply string, history []string) {
	t.Helper()
	turn := turnResult{threadID: "thread", turnID: "turn"}
	texts := map[string]string{}
	if thinking {
		turn.thinking = func(update runtime.ThinkingUpdate) {
			switch {
			case update.Message && update.Remove:
				history = append(history, "remove: "+texts[update.ItemID])
			case update.Message && update.Text != nil && update.Done:
				texts[update.ItemID] = *update.Text
				history = append(history, "message: "+*update.Text)
			case update.Message:
				t.Errorf("unexpected message update %+v", update)
			}
		}
	}
	seen := map[string]bool{}
	for _, event := range events {
		params := json.RawMessage(`{"threadId":"thread","turnId":"turn",` + event[1] + `}`)
		observeTool := func(update ToolUpdate) {
			if strings.HasPrefix(update.ItemID, "c") && !seen[update.ItemID] {
				seen[update.ItemID] = true
				history = append(history, "tool: "+update.ItemID)
			}
		}
		if err := turn.observe(message{Method: event[0], Params: params}, observeTool, func(string) {}); err != nil {
			t.Fatal(err)
		}
	}
	turn.removeReplyFromHistory()
	return turn.reply, history
}

func agentMessage(id, text string) [][2]string {
	item := `"item":{"id":"` + id + `","type":"agentMessage","text":"` + text + `"}`
	return [][2]string{{"item/started", `"item":{"id":"` + id + `","type":"agentMessage","text":""}`}, {"item/completed", item}}
}

func command(id string) [][2]string {
	item := `"item":{"id":"` + id + `","type":"commandExecution","command":"ls","cwd":"/","status":"inProgress"}`
	done := `"item":{"id":"` + id + `","type":"commandExecution","command":"ls","cwd":"/","status":"completed","exitCode":0,"aggregatedOutput":""}`
	return [][2]string{{"item/started", item}, {"item/completed", done}}
}

func TestCodexRecordsEarlierMessagesBetweenTheToolCalls(t *testing.T) {
	var events [][2]string
	for _, part := range [][][2]string{
		agentMessage("m1", "I'll check the README."), command("c1"),
		agentMessage("m2", "Now the tests."), command("c2"),
		agentMessage("m3", "The result is DONE."),
	} {
		events = append(events, part...)
	}
	reply, history := observeForHistory(t, true, events...)
	want := []string{"message: I'll check the README.", "tool: c1", "message: Now the tests.", "tool: c2"}
	if reply != "The result is DONE." || !slices.Equal(history, want) {
		t.Fatalf("reply %q, history %q; want the final message as the reply and %q", reply, history, want)
	}
}

// An item that starts after the last message, whatever its type, ends it as
// far as the history goes; once the turn completed the reply is not in it.
func TestCodexDoesNotRepeatTheReplyInTheHistoryAfterATrailingItem(t *testing.T) {
	for _, test := range []struct{ name, started, completed string }{
		{"reasoning", `"item":{"id":"r1","type":"reasoning","summary":[],"content":[]}`, `"item":{"id":"r1","type":"reasoning","summary":["Checked."],"content":[]}`},
		{"steering message", `"item":{"id":"u1","type":"userMessage","content":[{"type":"text","text":"Also check X"}]}`, `"item":{"id":"u1","type":"userMessage","content":[{"type":"text","text":"Also check X"}]}`},
		{"compaction", `"item":{"id":"k1","type":"contextCompaction"}`, `"item":{"id":"k1","type":"contextCompaction"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			var events [][2]string
			events = append(events, command("c1")...)
			events = append(events, agentMessage("m1", "DONE.")...)
			events = append(events, [2]string{"item/started", test.started}, [2]string{"item/completed", test.completed},
				[2]string{"turn/completed", `"turn":{"id":"turn","status":"completed"}`})
			reply, history := observeForHistory(t, true, events...)
			want := []string{"tool: c1", "message: DONE.", "remove: DONE."}
			if reply != "DONE." || !slices.Equal(history, want) {
				t.Fatalf("reply %q, history %q; want %q", reply, history, want)
			}
		})
	}
}

// A message that is cut off while it streams is the reply; the message
// before it stays in the history.
func TestCodexKeepsTheMessageBeforeAStreamingReplyInTheHistory(t *testing.T) {
	var events [][2]string
	events = append(events, agentMessage("m1", "I'll check.")...)
	events = append(events, command("c1")...)
	events = append(events, [2]string{"item/started", `"item":{"id":"m2","type":"agentMessage","text":""}`},
		[2]string{"item/agentMessage/delta", `"itemId":"m2","delta":"Half an ans"`})
	reply, history := observeForHistory(t, true, events...)
	if want := []string{"message: I'll check.", "tool: c1"}; reply != "Half an ans" || !slices.Equal(history, want) {
		t.Fatalf("reply %q, history %q; want %q", reply, history, want)
	}
}

func TestCodexRecordsNoMessagesWithoutAHistoryObserver(t *testing.T) {
	var events [][2]string
	events = append(events, agentMessage("m1", "One.")...)
	events = append(events, command("c1")...)
	events = append(events, agentMessage("m2", "Two.")...)
	reply, history := observeForHistory(t, false, events...)
	if reply != "Two." || !slices.Equal(history, []string{"tool: c1"}) {
		t.Fatalf("reply %q, history %q", reply, history)
	}
}
