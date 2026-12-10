package claudecode

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const (
	sendNowHandshake = `{"type":"control_response","response":{"request_id":"initialize","subtype":"success"}}`
	sendNowInit      = `{"type":"system","subtype":"init","session_id":"session-1","permissionMode":"acceptEdits","tools":["Bash","Edit","Glob","Grep","Read","Write"],"mcp_servers":[]}`
	sendNowChecked   = `{"type":"result","subtype":"success","session_id":"session-1","num_turns":0}`
)

// sendNowTurn runs readWritingTurn on a scripted Claude Code: lines go to
// its output, and what it writes to Claude Code's input comes back on
// written.
type sendNowTurn struct {
	t        *testing.T
	output   *io.PipeWriter
	written  chan map[string]any
	steering *worker.Steering
	turn     *turnUpdates
	done     chan error
	// inputClosed closes when the turn closed Claude Code's input, which
	// ends a real Claude Code once it has no turn left to run.
	inputClosed chan struct{}
}

func startSendNowTurn(t *testing.T) *sendNowTurn {
	t.Helper()
	stream, childInput, err := newControlStream(t.Context(), &exec.Cmd{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stream.close(); _ = childInput.Close() })

	reader, writer := io.Pipe()
	t.Cleanup(func() { _ = writer.Close() })
	f := &sendNowTurn{t: t, output: writer, written: make(chan map[string]any, 16), steering: &worker.Steering{}, done: make(chan error, 1), inputClosed: make(chan struct{})}
	f.turn = &turnUpdates{id: "session-1", tool: func(runtime.ToolUpdate) {}, reply: func(string) {}, steering: f.steering}
	go func() {
		defer close(f.inputClosed)
		lines := bufio.NewScanner(childInput)
		for lines.Scan() {
			var value map[string]any
			if json.Unmarshal(lines.Bytes(), &value) == nil {
				f.written <- value
			}
		}
	}()
	session := Session{id: "session-1", role: worker.Writing}
	go func() {
		f.done <- session.readWritingTurn(bufio.NewScanner(reader), f.turn, stream, "test task", func() error { return nil })
	}()

	f.emit(sendNowHandshake, sendNowInit, sendNowChecked, sendNowInit)
	return f
}

func (f *sendNowTurn) emit(lines ...string) {
	f.t.Helper()
	for _, line := range lines {
		if _, err := fmt.Fprintln(f.output, line); err != nil {
			f.t.Fatal(err)
		}
	}
}

// sendNow sends text within ctx once the turn takes messages. It returns
// the uuid Claude Code received it with and the outcome of the send, which
// comes once Claude Code confirms the message or ctx ends.
func (f *sendNowTurn) sendNow(ctx context.Context, text string) (string, <-chan error) {
	f.t.Helper()
	sent := make(chan error, 1)
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for {
			err := f.steering.Send(ctx, text)
			if !errors.Is(err, worker.ErrNoRunningTurn) || time.Now().After(deadline) {
				sent <- err
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()

	for {
		select {
		case value := <-f.written:
			message, _ := value["message"].(map[string]any)
			if value["type"] == "user" && message["content"] == text {
				id, _ := value["uuid"].(string)
				if id == "" || value["client_composed"] != true {
					f.t.Fatalf("message sent now = %v, want a uuid and client_composed", value)
				}
				return id, sent
			}
		case err := <-sent:
			f.t.Fatalf("send now = %v before the message reached Claude Code's input", err)
		case <-time.After(5 * time.Second):
			f.t.Fatal("the message did not reach Claude Code's input")
		}
	}
}

// confirmed returns the outcome of a send, which must come soon.
func confirmed(t *testing.T, sent <-chan error) error {
	t.Helper()
	select {
	case err := <-sent:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("the send did not return")
		return nil
	}
}

// unconfirmed checks that a send has not returned yet.
func unconfirmed(t *testing.T, sent <-chan error) {
	t.Helper()
	select {
	case err := <-sent:
		t.Fatalf("send now returned %v before Claude Code confirmed the message", err)
	case <-time.After(200 * time.Millisecond):
	}
}

func (f *sendNowTurn) finished() error {
	f.t.Helper()
	select {
	case <-f.inputClosed:
	case <-time.After(5 * time.Second):
		f.t.Fatal("the turn kept Claude Code's input open")
	}
	_ = f.output.Close()
	select {
	case err := <-f.done:
		return err
	case <-time.After(5 * time.Second):
		f.t.Fatal("the turn did not end")
		return nil
	}
}

func (f *sendNowTurn) running() {
	f.t.Helper()
	select {
	case <-f.inputClosed:
		f.t.Fatal("the turn closed Claude Code's input while a message sent now waited for its turn")
	case <-time.After(200 * time.Millisecond):
	}
}

func replayLine(id, text string) string {
	return fmt.Sprintf(`{"type":"user","isReplay":true,"uuid":%q,"session_id":"session-1","message":{"role":"user","content":%q}}`, id, text)
}

func resultLine(text string) string {
	return fmt.Sprintf(`{"type":"result","subtype":"success","is_error":false,"result":%q,"session_id":"session-1"}`, text)
}

func TestClaudeCodeMessageSentNowJoinsTheRunningTurn(t *testing.T) {
	f := startSendNowTurn(t)
	id, sent := f.sendNow(t.Context(), "Use the second approach.")
	unconfirmed(t, sent)

	f.emit(replayLine(id, "Use the second approach."))
	if err := confirmed(t, sent); err != nil {
		t.Fatalf("send now after Claude Code's echo = %v", err)
	}
	f.emit(resultLine("Done with the second approach."))

	if err := f.finished(); err != nil || f.turn.result.Text != "Done with the second approach." {
		t.Fatalf("turn = %v, result %q", err, f.turn.result.Text)
	}
	if err := f.steering.Send(t.Context(), "late"); !errors.Is(err, worker.ErrNoRunningTurn) {
		t.Fatalf("send after the turn = %v, want ErrNoRunningTurn", err)
	}
}

// A message that arrives as the turn ends gets a turn of its own in the same
// process, and that turn's result is the request's.
func TestClaudeCodeMessageSentAsTheTurnEndsGetsAnotherTurn(t *testing.T) {
	f := startSendNowTurn(t)
	id, sent := f.sendNow(t.Context(), "One more thing.")

	f.emit(resultLine("First answer."))
	f.running()
	unconfirmed(t, sent)
	f.emit(sendNowInit, replayLine(id, "One more thing."), resultLine("Answered the message too."))
	if err := confirmed(t, sent); err != nil {
		t.Fatalf("send now = %v", err)
	}

	if err := f.finished(); err != nil || f.turn.result.Text != "Answered the message too." || !f.turn.result.Seen {
		t.Fatalf("turn = %v, result %+v", err, f.turn.result)
	}
}

// The bytes leaving for Claude Code's input are no confirmation: without
// Claude Code's echo by the deadline the outcome is unknown, and the turn
// stays open for the message, which Claude Code may still take.
func TestClaudeCodeMessageSentNowWithoutAnEchoHasAnUnknownOutcome(t *testing.T) {
	f := startSendNowTurn(t)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()

	id, sent := f.sendNow(ctx, "Use the second approach.")

	if err := confirmed(t, sent); !errors.Is(err, worker.ErrDeliveryUnconfirmed) {
		t.Fatalf("send now without an echo = %v, want ErrDeliveryUnconfirmed", err)
	}
	f.emit(resultLine("First answer."))
	f.running()
	f.emit(sendNowInit, replayLine(id, "Use the second approach."), resultLine("Answered it late."))
	if err := f.finished(); err != nil || f.turn.result.Text != "Answered it late." {
		t.Fatalf("turn = %v, result %q", err, f.turn.result.Text)
	}
}

func TestClaudeCodeSessionWithoutControlStreamCannotTakeMessages(t *testing.T) {
	steering := &worker.Steering{}
	session := &Session{role: worker.ReadOnly}
	if session.controlled() {
		t.Fatal("a read-only session without dependency caches uses the control stream")
	}
	session.refuseSendNow(worker.Request{Steering: steering})
	if steering.Unavailable() != plainTextTask {
		t.Fatalf("unavailable = %q", steering.Unavailable())
	}
}

// A Claude Code that stops reading its input does not hold a message sent
// now past the caller's deadline.
func TestClaudeCodeMessageSentNowGivesUpAtTheDeadline(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reader.Close(); writer.Close() })
	stream := &controlStream{context: t.Context(), input: writer, encoder: json.NewEncoder(writer)}

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := stream.sendNow(canceled, "Use the second approach."); !errors.Is(err, context.Canceled) {
		t.Fatalf("send now with a canceled context = %v", err)
	}

	ctx, stop := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer stop()
	started := time.Now()
	if err := stream.sendNow(ctx, strings.Repeat("x", 1<<20)); err == nil {
		t.Fatal("a write nobody reads succeeded")
	}
	if waited := time.Since(started); waited > 700*time.Millisecond {
		t.Fatalf("send now waited %s past a 100ms deadline", waited)
	}
}

func TestClaudeCodeSaysBeforeTheTurnWhichWorkersCannotTakeMessages(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if reason := (Backend{}).SendNowUnavailable(nil, worker.Descriptor{Role: worker.ReadOnly}); reason != plainTextTask {
		t.Fatalf("read-only worker without dependency caches = %q", reason)
	}
	if reason := (Backend{}).SendNowUnavailable(nil, worker.Descriptor{Role: worker.Writing}); reason != "" {
		t.Fatalf("writing worker = %q", reason)
	}
}
