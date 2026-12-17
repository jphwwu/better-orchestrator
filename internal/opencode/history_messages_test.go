package opencode

import (
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

// runForHistory runs a turn and returns what it handed the request's history,
// in order: messages as "message: text", removals as "remove: text", and each
// tool call as "tool: ID".
func runForHistory(t *testing.T, lines ...string) (reply string, history []string) {
	t.Helper()
	session := replyFixture(t, lines...)
	items := map[string]string{}
	session.ObserveThinking = func(update runtime.ThinkingUpdate) {
		switch {
		case update.Message && update.Remove:
			history = append(history, "remove: "+items[update.ItemID])
		case update.Message:
			if update.Text == nil || !update.Done || update.Delta != "" {
				t.Errorf("message update %+v: want the whole text, done", update)
			}
			items[update.ItemID] = *update.Text
			history = append(history, "message: "+*update.Text)
		}
	}
	reply, err := session.Run(t.Context(), "Review the README.", func(update runtime.ToolUpdate) {
		if update.Kind != "" {
			history = append(history, "tool: "+update.ItemID)
		}
	}, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	return reply, history
}

func TestOpenCodeRecordsEarlierMessagesBetweenTheToolCalls(t *testing.T) {
	reply, history := runForHistory(t,
		messageChunk("", "I'll check the README."), toolStart("1"), toolDone("1"),
		messageChunk("", "Now the tests."), toolStart("2"), toolDone("2"),
		messageChunk("", "The result "), messageChunk("", "is DONE."),
	)
	want := []string{"message: I'll check the README.", "tool: 1", "message: Now the tests.", "tool: 2"}
	if reply != "The result is DONE." || !slices.Equal(history, want) {
		t.Fatalf("reply %q, history %q; want the final message as the reply and %q in the history", reply, history, want)
	}
}

func TestOpenCodeRecordsAMessageWhenTheNextMessageStartsWithoutAToolCall(t *testing.T) {
	reply, history := runForHistory(t, messageChunk("a", "First."), messageChunk("b", "Second."))
	if want := []string{"message: First."}; reply != "Second." || !slices.Equal(history, want) {
		t.Fatalf("reply %q, history %q; want %q", reply, history, want)
	}
}

// A last message without text leaves the one before it as the reply, which
// the history does not repeat.
func TestOpenCodeDoesNotRepeatTheReplyInTheHistory(t *testing.T) {
	reply, history := runForHistory(t,
		messageChunk("", "The result is DONE."), toolStart("1"), toolDone("1"), messageChunk("", "  \\n"),
	)
	want := []string{"message: The result is DONE.", "tool: 1", "remove: The result is DONE."}
	if reply != "The result is DONE." || !slices.Equal(history, want) {
		t.Fatalf("reply %q, history %q; want %q", reply, history, want)
	}
}

// Reasoning after the final message ends it too; it is still the reply.
func TestOpenCodeDoesNotRepeatTheReplyAfterTrailingReasoning(t *testing.T) {
	reply, history := runForHistory(t, messageChunk("", "DONE."), acpThinkingChunk("t", "afterthought"))
	if want := []string{"message: DONE.", "remove: DONE."}; reply != "DONE." || !slices.Equal(history, want) {
		t.Fatalf("reply %q, history %q; want %q", reply, history, want)
	}
}

// A failed turn keeps its whole text as the reply; the history still shows
// the messages between the steps.
func TestOpenCodeFailedTurnKeepsTheEarlierMessagesInTheHistory(t *testing.T) {
	session := replyFixtureStopping(t, "max_tokens", messageChunk("", "OK."), toolStart("1"), toolDone("1"), messageChunk("", "Cut off."))
	var messages []string
	session.ObserveThinking = func(update runtime.ThinkingUpdate) {
		if update.Message && !update.Remove {
			messages = append(messages, *update.Text)
		}
	}
	reply, err := session.Run(t.Context(), "Do it.", func(runtime.ToolUpdate) {}, func(string) {})
	if err == nil || reply != "OK.\n\nCut off." || !slices.Equal(messages, []string{"OK."}) {
		t.Fatalf("Run = %q, %v, messages %q; want the whole text and the earlier message", reply, err, messages)
	}
}

func TestOpenCodeRecordsNoMessagesWithoutAHistoryObserver(t *testing.T) {
	session := replyFixture(t, messageChunk("", "One."), toolStart("1"), messageChunk("", "Two."))
	reply, err := session.Run(t.Context(), "Do it.", func(runtime.ToolUpdate) {}, func(string) {})
	if err != nil || !strings.HasSuffix(reply, "Two.") {
		t.Fatalf("Run = %q, %v", reply, err)
	}
}
