package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
	"time"
)

func messageChunk(messageID, text string) string {
	return `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-1","update":{"sessionUpdate":"agent_message_chunk","messageId":"` + messageID + `","content":{"type":"text","text":"` + text + `"}}}}`
}

func toolStart(id string) string {
	return `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-1","update":{"sessionUpdate":"tool_call","toolCallId":"` + id + `","title":"read","kind":"read","status":"pending"}}}`
}

func toolDone(id string) string {
	return `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-1","update":{"sessionUpdate":"tool_call_update","toolCallId":"` + id + `","status":"completed"}}}`
}

// replyFixture answers the first prompt with lines, a script of ACP messages.
func replyFixture(t *testing.T, lines ...string) *Session {
	t.Helper()
	return replyFixtureStopping(t, "end_turn", lines...)
}

// replyFixtureStopping is replyFixture with another ACP stop reason.
func replyFixtureStopping(t *testing.T, stopReason string, lines ...string) *Session {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	script := ""
	for _, line := range lines {
		raw, _ := json.Marshal(line)
		script += "printf '%s\\n' " + string(shellQuote(raw)) + "\n"
	}
	process := exec.CommandContext(ctx, "/bin/sh", "-c", `
while IFS= read -r line; do
  case "$line" in
  *'"session/prompt"'*)
`+script+`
    printf '{"jsonrpc":"2.0","id":1,"result":{"stopReason":"`+stopReason+`"}}\n';;
  esac
done
`)
	session, err := startProcess(ctx, process, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Close)
	session.sessionID = "session-1"
	return session
}

// shellQuote quotes the JSON string raw (with its quotes) for /bin/sh by
// unwrapping it into a single-quoted word.
func shellQuote(raw []byte) []byte {
	var text string
	_ = json.Unmarshal(raw, &text)
	quoted := []byte{'\''}
	for _, b := range []byte(text) {
		if b == '\'' {
			quoted = append(quoted, []byte(`'\''`)...)
			continue
		}
		quoted = append(quoted, b)
	}
	return append(quoted, '\'')
}

// The reply is the model's last message; what it said between its tool calls
// is not part of it, and the live reply ends on the same text.
func TestOpenCodeReplyIsTheLastMessageAfterSeveralToolCalls(t *testing.T) {
	for _, test := range []struct {
		name  string
		lines []string
		want  string
	}{
		{"messages without IDs", []string{
			messageChunk("", "I'll check the README."), toolStart("1"), toolDone("1"),
			messageChunk("", "Now the tests."), toolStart("2"), toolDone("2"),
			messageChunk("", "The result "), messageChunk("", "is DONE."),
		}, "The result is DONE."},
		{"one message ID reused after the tool calls", []string{
			messageChunk("m", "I'll check the README."), toolStart("1"), toolDone("1"),
			messageChunk("m", "Now the tests."), toolStart("2"), toolDone("2"),
			messageChunk("m", "DONE."),
		}, "DONE."},
		{"message IDs change without a tool call", []string{
			messageChunk("a", "First."), messageChunk("b", "Second."),
		}, "Second."},
		{"an empty last message keeps the text before it", []string{
			messageChunk("", "The result is DONE."), toolStart("1"), toolDone("1"), messageChunk("", "  \\n"),
		}, "The result is DONE."},
	} {
		t.Run(test.name, func(t *testing.T) {
			session := replyFixture(t, test.lines...)
			var live string
			reply, err := session.Run(t.Context(), "Review the README.", func(runtime.ToolUpdate) {}, func(text string) { live = text })
			if err != nil || reply != test.want {
				t.Fatalf("Run = %q, %v; want %q", reply, err, test.want)
			}
			if live != reply {
				t.Errorf("live reply = %q, stored %q; want them equal", live, reply)
			}
		})
	}
}

// A message sent now is answered by a message after the earlier ones, so the
// reply is that answer, not the text before it.
func TestOpenCodeReplyOfATurnWithASendNowMessageIsItsAnswer(t *testing.T) {
	session := injectionFixture(t, false)
	working := make(chan struct{})
	started := false
	type outcome struct {
		reply, live string
		err         error
	}
	done := make(chan outcome, 1)
	go func() {
		var live string
		reply, err := session.Run(t.Context(), "Review the README.", nil, func(text string) {
			live = text
			if !started {
				started = true
				close(working)
			}
		})
		done <- outcome{reply, live, err}
	}()
	<-working
	if err := session.Steering.Send(t.Context(), "Use the second approach."); err != nil {
		t.Fatal(err)
	}
	result := <-done
	if result.err != nil || result.reply != "Did the second approach." || result.live != result.reply {
		t.Fatalf("Run = %q (live %q), %v; want the answer to the message", result.reply, result.live, result.err)
	}
}

func TestOpenCodeRefusalNamesTheModelAndKeepsTheTextWrittenSoFar(t *testing.T) {
	session := replyFixtureStopping(t, "refusal", messageChunk("", "I started, but"))
	session.modelID = "github-copilot/gpt-5.6-luna"
	reply, err := session.Run(t.Context(), "Do it.", func(runtime.ToolUpdate) {}, func(string) {})
	var refused *worker.ModelRefusedError
	if !errors.As(err, &refused) || refused.Model != session.modelID {
		t.Fatalf("Run error = %v, want a ModelRefusedError for %s", err, session.modelID)
	}
	want := "the model github-copilot/gpt-5.6-luna refused the request (ACP stop reason refusal)"
	if err.Error() != want || reply != "I started, but" {
		t.Errorf("Run = %q, %v; want %q and the text before the refusal", reply, err, want)
	}
}

// A turn that ends with an error keeps the whole text, not only its last message.
func TestOpenCodeFailedTurnKeepsEveryMessage(t *testing.T) {
	session := replyFixtureStopping(t, "max_tokens", messageChunk("", "OK."), toolStart("1"), toolDone("1"), messageChunk("", "Info: cancelled."))
	var live string
	reply, err := session.Run(t.Context(), "Do it.", func(runtime.ToolUpdate) {}, func(text string) { live = text })
	if err == nil || reply != "OK.\n\nInfo: cancelled." || live != reply {
		t.Fatalf("Run = %q (live %q), %v; want every message of the failed turn", reply, live, err)
	}
}
