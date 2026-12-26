package codex

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestCodexWriterDisconnectAfterTurnStarted(t *testing.T) {
	for _, event := range []message{
		{Method: "turn/started", Params: json.RawMessage(`{"threadId":"thread","turn":{"id":"turn"}}`)},
		{ID: json.RawMessage("1"), Result: json.RawMessage(`{"turn":{"id":"turn"}}`)},
	} {
		reader, input, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		defer input.Close()
		session := &Session{context: t.Context(), thread: "thread", branch: "worker", input: input, incoming: make(chan incomingMessage, 1)}
		session.incoming <- incomingMessage{message: event}
		close(session.incoming)
		_, err = session.Run(t.Context(), "task", ModelSettings{}, nil, func(ToolUpdate) {}, func(string) {})
		if !errors.Is(err, errAppServerDisconnected) || !errors.Is(err, worker.ErrUncertainWrite) ||
			strings.Contains(err.Error(), "did not confirm the prompt") {
			t.Fatalf("disconnect after %+v: %v", event, err)
		}
	}
}

func TestCodexReaderDisconnectSaysThatNothingRestarts(t *testing.T) {
	reader, input, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer input.Close()
	session := &Session{context: t.Context(), thread: "thread", input: input, incoming: make(chan incomingMessage)}
	close(session.incoming)

	_, err = session.Run(t.Context(), "task", ModelSettings{}, nil, func(ToolUpdate) {}, func(string) {})
	if !errors.Is(err, errAppServerDisconnected) || errors.Is(err, worker.ErrUncertainWrite) ||
		!strings.Contains(err.Error(), "Nothing restarts on its own; send a follow-up") {
		t.Fatalf("disconnect of a read-only worker: %v", err)
	}
}

// finishedItem is the update the adapter sends for a finished item.
func finishedItem(t *testing.T, session *Session, raw string) ToolUpdate {
	t.Helper()
	var item toolItem
	if err := json.Unmarshal([]byte(raw), &item); err != nil {
		t.Fatal(err)
	}

	update, ok := item.update("turn", true)
	if !ok {
		t.Fatalf("no update for %s", raw)
	}
	session.turn.applyOwnAnswer(&update)
	return update
}

func TestCodexUpdatesTellWhatBecameOfEachCommand(t *testing.T) {
	session := neverSession(t, worker.Descriptor{Role: worker.Writing, StartPolicy: worker.StartPolicy{Commit: worker.CommitNever, AskApprovals: true}})

	ran := finishedItem(t, session, `{"id":"ran","type":"commandExecution","status":"completed","command":"go test","exitCode":0}`)
	if ran.Status != "completed" || *ran.ExitCode != 0 || ran.Refusal != "" {
		t.Errorf("a command that ran: %+v", ran)
	}

	failed := finishedItem(t, session, `{"id":"failed","type":"commandExecution","status":"failed","command":"go test","exitCode":2}`)
	if failed.Status != "failed" || *failed.ExitCode != 2 {
		t.Errorf("a command that failed: %+v", failed)
	}

	// The user's denial is an approval of the request; the adapter reports the
	// declined item without a reason of its own.
	denied := finishedItem(t, session, `{"id":"user","type":"commandExecution","status":"declined","command":"rm x"}`)
	if denied.Status != "declined" || denied.Refusal != "" || denied.ExitCode != nil {
		t.Errorf("a command the user denied: %+v", denied)
	}

	observer := &ApprovalObserver{Writable: true}
	steer, handled := session.answerInsideWorktree(observer, runtime.Operation{
		ItemID: "refused", Kind: "command", Command: "git push origin HEAD", Cwd: session.checkout,
	})
	refused := finishedItem(t, session, `{"id":"refused","type":"commandExecution","status":"declined","command":"git push origin HEAD"}`)
	if !handled || refused.Refusal != steer || !strings.Contains(refused.Refusal, "commit: never") || refused.Status != "declined" {
		t.Errorf("a command refused by policy: %+v, steer %q", refused, steer)
	}

	if _, handled := session.answerInsideWorktree(observer, runtime.Operation{
		ItemID: "read", Kind: "command", Command: "ls", Cwd: session.checkout,
	}); !handled {
		t.Fatal("an escalated read was not handled")
	}
	if read := finishedItem(t, session, `{"id":"read","type":"commandExecution","status":"declined","command":"ls"}`); read.Refusal != noEscalationNeeded {
		t.Errorf("an escalated read: %+v", read)
	}
}

func TestCodexShowsACommandTheBrokerRanAsRanWithItsExitCode(t *testing.T) {
	session := neverSession(t, worker.Descriptor{Role: worker.Writing})

	// Codex reports an escalation the broker answered as declined.
	session.turn.recordBrokered("escalated", "1 file changed", 0)
	ran := finishedItem(t, session, `{"id":"escalated","type":"commandExecution","status":"declined","command":"git commit -m x"}`)
	if ran.Status != "completed" || *ran.ExitCode != 0 || *ran.Output != "1 file changed" || ran.Refusal != "" {
		t.Errorf("a brokered commit that succeeded: %+v", ran)
	}

	session.turn.recordBrokered("rejected", "nothing to commit", 1)
	failed := finishedItem(t, session, `{"id":"rejected","type":"commandExecution","status":"declined","command":"git commit -m x"}`)
	if failed.Status != "failed" || *failed.ExitCode != 1 {
		t.Errorf("a brokered commit that failed: %+v", failed)
	}

	// The dedicated tool: the fixture has no real worktree, so the broker stops with exit code 1.
	worktreeGitCall(t, session, "git add a.txt")
	tool := finishedItem(t, session, `{"id":"call","type":"dynamicToolCall","status":"failed","tool":"`+worktreeGitToolName+
		`","arguments":{"command":"git add a.txt"}}`)
	if tool.Kind != "exec" || tool.Call != "git add a.txt" || tool.Status != "failed" || *tool.ExitCode != 1 {
		t.Errorf("the Git tool: %+v", tool)
	}
}
