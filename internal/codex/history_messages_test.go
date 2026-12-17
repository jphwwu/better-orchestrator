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
// (item IDs starting with "c") as "tool: ID" when it first shows. reply is
// the turn's reply at the end.
func observeForHistory(t *testing.T, thinking bool, events ...[2]string) (reply string, history []string) {
	t.Helper()
	turn := turnResult{threadID: "thread", turnID: "turn"}
	if thinking {
		turn.thinking = func(update runtime.ThinkingUpdate) {
			if update.Message && !update.Remove && update.Text != nil && update.Done {
				history = append(history, "message: "+*update.Text)
			} else {
				t.Errorf("unexpected update %+v", update)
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
