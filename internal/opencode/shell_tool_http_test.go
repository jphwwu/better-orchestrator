package opencode

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const shellMessage = `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"shell","arguments":{"command":"ls"},"_meta":{"ai.opencode/sessionID":"session"}}}`

type heldBody struct {
	io.Reader
	started chan struct{}
	release chan struct{}
}

func (b *heldBody) Read(p []byte) (int, error) {
	select {
	case <-b.started:
	default:
		close(b.started)
	}
	<-b.release
	return b.Reader.Read(p)
}

func TestOpenCodeBindsTheCallBeforeReadingTheBody(t *testing.T) {
	for name, message := range map[string]string{
		"shell":       shellMessage,
		"github_read": `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"github_read","arguments":{"operation":"issue_view","repository":"org/repo","number":1},"_meta":{"ai.opencode/sessionID":"session"}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			for _, earlier := range []bool{false, true} {
				tool := newWorkerTool(true, []string{"org/repo"})
				tool.Token, tool.Host = "worker", "example.com"
				tool.setSession("session")
				if earlier {
					tool.beginTurn()
				}
				body := &heldBody{Reader: strings.NewReader(message), started: make(chan struct{}), release: make(chan struct{})}
				req := httptest.NewRequest(http.MethodPost, "/mcp", body)
				req.Header.Set("Authorization", "Bearer worker")
				done := make(chan string, 1)
				go func() {
					w := httptest.NewRecorder()
					tool.ServeHTTP(w, req)
					done <- w.Body.String()
				}()
				select {
				case <-body.started:
				case <-time.After(time.Second):
					close(body.release)
					t.Fatal("body was never read")
				}
				tool.beginTurn()
				close(body.release)
				select {
				case call := <-tool.calls:
					tool.Close()
					t.Fatalf("call from earlier turn %v reached the new event loop with turn %d", earlier, call.turn)
				case answer := <-done:
					if !strings.Contains(answer, "earlier request") {
						t.Errorf("the call was not refused: %s", answer)
					}
				case <-time.After(time.Second):
					tool.Close()
					t.Fatal("the late call hung")
				}
			}
		})
	}
}

type truncatedBody struct{}

func (truncatedBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestOpenCodeRejectsAnIncompleteOrTrailingMessage(t *testing.T) {
	for name, body := range map[string]io.Reader{
		"incomplete":     strings.NewReader(shellMessage[:len(shellMessage)-1]),
		"trailing":       strings.NewReader(shellMessage + "{}"),
		"announced more": io.MultiReader(strings.NewReader(shellMessage), truncatedBody{}),
	} {
		tool := newWorkerTool(true, nil)
		tool.Token, tool.Host = "worker", "example.com"
		tool.calls = make(chan shellToolCall, 1)
		tool.setSession("session")
		ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp", body)
		req.Header.Set("Authorization", "Bearer worker")
		w := httptest.NewRecorder()
		tool.ServeHTTP(w, req)
		cancel()
		if len(tool.calls) != 0 || !strings.Contains(w.Body.String(), "parse error") {
			t.Errorf("%s: %d calls, answer %s", name, len(tool.calls), w.Body.String())
		}
	}
}

func TestOpenCodeRepliesStayWithTheirCalls(t *testing.T) {
	tool := newWorkerTool(true, nil)
	tool.Token, tool.Host = "worker", "example.com"
	tool.setSession("session")
	tool.beginTurn()
	defer tool.Close()

	output := make(map[string]chan string)
	for _, command := range []string{"first", "second"} {
		done := make(chan string, 1)
		output[command] = done
		go func() {
			body := strings.Replace(shellMessage, `"ls"`, `"`+command+`"`, 1)
			req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer worker")
			w := httptest.NewRecorder()
			tool.ServeHTTP(w, req)
			done <- w.Body.String()
		}()
	}

	var pending []shellToolCall
	for range 2 {
		select {
		case call := <-tool.calls:
			pending = append(pending, call)
		case <-time.After(time.Second):
			t.Fatal("parallel calls did not reach the event loop")
		}
	}
	for i := len(pending) - 1; i >= 0; i-- {
		call := pending[i]
		call.answer(shellToolResult{text: call.input.Command})
		call.answer(shellToolResult{text: "duplicate"})
	}
	for command, done := range output {
		select {
		case answer := <-done:
			if !strings.Contains(answer, `"text":"`+command+`"`) || strings.Contains(answer, "duplicate") {
				t.Errorf("call %s got %s", command, answer)
			}
		case <-time.After(time.Second):
			t.Fatal("missing call answer")
		}
	}
}

func TestOpenCodeStopsWaitingForAnAbsentReceiverOrAnswer(t *testing.T) {
	for _, received := range []bool{false, true} {
		tool := newWorkerTool(true, nil)
		tool.Token, tool.Host = "worker", "example.com"
		tool.setSession("session")
		tool.beginTurn()
		ctx, cancel := context.WithCancel(t.Context())
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp", strings.NewReader(shellMessage))
		req.Header.Set("Authorization", "Bearer worker")
		done := make(chan string, 1)
		go func() {
			w := httptest.NewRecorder()
			tool.ServeHTTP(w, req)
			done <- w.Body.String()
		}()

		var pending shellToolCall
		if received {
			select {
			case pending = <-tool.calls:
			case <-time.After(time.Second):
				cancel()
				t.Fatal("the call never reached the event loop")
			}
		}
		cancel()
		select {
		case answer := <-done:
			if !strings.Contains(answer, "call ended") {
				t.Errorf("canceled call = %s", answer)
			}
		case <-time.After(time.Second):
			t.Fatal("canceled call did not return")
		}
		if received {
			pending.answer(shellToolResult{text: "late answer"})
			if pending.ctx.Err() == nil {
				t.Error("the abandoned command still has a live context")
			}
		}
		tool.Close()
	}
}
