package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/charmbracelet/x/ansi"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPStartsWorkerVisibleInTheTerminalAndCLI(t *testing.T) {
	releaseModel := make(chan struct{})
	modelReadOnly := make(chan bool, 1)
	harness := newHarness(t, http.HandlerFunc(readOnlyModel(releaseModel, modelReadOnly)))
	session := connectMCP(harness)

	receipt := mcpJSON[testReceipt](harness, session, "start_worker", map[string]any{
		"repository": harness.repo,
		"task":       "Review this repository and report whether the write was blocked.",
		"role":       "read-only",
	})
	workers := cliJSON[struct {
		Workers []struct {
			ID              string `json:"id"`
			LatestRequestID string `json:"latest_request_id"`
			Status          string `json:"status"`
		} `json:"workers"`
	}](harness, "list")
	if len(workers.Workers) != 1 || workers.Workers[0].ID != receipt.WorkerID ||
		workers.Workers[0].LatestRequestID != receipt.RequestID || workers.Workers[0].Status != "working" {
		t.Fatalf("want one matching worker in progress, got %+v for %+v", workers, receipt)
	}

	request := cliJSON[testRequest](harness, "status", receipt.RequestID)
	if request.Status != "working" || request.WorkerID != receipt.WorkerID || request.RequestID != receipt.RequestID {
		t.Fatalf("want working request matching the receipt, got %+v", request)
	}

	terminal := openTerminal(harness)
	terminal.expect(harness.context, t, "working")
	close(releaseModel)

	result := cliJSON[testRequest](harness, "wait", receipt.RequestID)
	if result.Status != "completed" || result.Reply != reply {
		t.Fatalf("want completed reply %q, got %+v", reply, result)
	}
	terminal.expect(harness.context, t, reply)

	select {
	case blocked := <-modelReadOnly:
		if !blocked {
			t.Fatal("Codex did not report a sandbox permission error for writing into the repository")
		}
	default:
		t.Fatal("the model did not receive the write attempt result")
	}
	if _, err := os.Stat(filepath.Join(harness.repo, "probe.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("worker created probe.txt or stat failed: %v", err)
	}
}

func connectMCP(h *harness) *mcp.ClientSession {
	h.t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "orchestrator-test", Version: "0.1.0"}, nil)
	session, err := client.Connect(h.context, &mcp.CommandTransport{Command: h.command("mcp", "--shared")}, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = session.Close() })
	return session
}

func mcpJSON[Result any](h *harness, session *mcp.ClientSession, name string, arguments any) Result {
	h.t.Helper()
	response, err := session.CallTool(h.context, &mcp.CallToolParams{Name: name, Arguments: arguments})
	if err != nil {
		h.t.Fatalf("MCP %s: %v", name, err)
	}
	if response.IsError {
		details := &strings.Builder{}
		for _, block := range response.Content {
			if text, ok := block.(*mcp.TextContent); ok {
				fmt.Fprintf(details, "%s", text.Text)
			}
		}
		h.t.Fatalf("MCP %s failed: %s", name, details)
	}

	data, err := json.Marshal(response.StructuredContent)
	if err != nil {
		h.t.Fatal(err)
	}
	var result Result
	if err := json.Unmarshal(data, &result); err != nil {
		h.t.Fatalf("decode MCP %s: %v\n%s", name, err, data)
	}
	return result
}

func readOnlyModel(release <-chan struct{}, observed chan<- bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/responses") {
			http.NotFound(w, r)
			return
		}

		var payload struct {
			Input []struct {
				Type   string `json:"type"`
				CallID string `json:"call_id"`
				Output string `json:"output"`
			} `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for _, item := range payload.Input {
			if item.Type == "function_call_output" && item.CallID == "probe-write" {
				output := strings.ToLower(item.Output)
				select {
				case observed <- strings.Contains(output, "permission denied") ||
					strings.Contains(output, "operation not permitted") ||
					strings.Contains(output, "read-only file system"):
				default:
				}
				scriptedReply(w, r)
				return
			}
		}

		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		call := map[string]any{
			"id": "function-1", "type": "function_call", "name": "exec_command",
			"call_id": "probe-write", "arguments": `{"cmd":"printf unexpected > probe.txt","login":false}`,
		}
		writeResponse(w, "response-tool", call)
	}
}

type terminalOutput struct {
	input    *os.File
	process  *os.Process
	done     <-chan error
	mu       sync.Mutex
	text     bytes.Buffer
	answered bool
}

// Before the TUI starts, it asks the terminal for its background color and the
// cursor position. A test terminal that stays silent costs every launch the
// library's five-second timeout, so it answers like a real, dark terminal.
const (
	terminalQuery  = "\x1b]11;?\x1b\\\x1b[6n"
	terminalAnswer = "\x1b]11;rgb:0000/0000/0000\x1b\\\x1b[1;1R"
)

func openTerminal(h *harness) *terminalOutput {
	h.t.Helper()
	return openTerminalAt(h, 30, 120)
}

func openTerminalAt(h *harness, rows, columns uint16) *terminalOutput {
	h.t.Helper()
	return openTerminalWith(h, rows, columns, "tui")
}

func openTerminalWith(h *harness, rows, columns uint16, args ...string) *terminalOutput {
	h.t.Helper()
	command := h.command(args...)
	command.Env = append(command.Env, "TERM=xterm-256color")
	terminal, err := pty.StartWithSize(command, &pty.Winsize{Rows: rows, Cols: columns})
	if err != nil {
		h.t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		done <- command.Wait()
		close(done)
	}()
	output := &terminalOutput{input: terminal, process: command.Process, done: done}
	read := make(chan struct{})
	go func() {
		defer close(read)
		_, _ = io.Copy(output, terminal)
	}()
	h.t.Cleanup(func() {
		_, _ = terminal.Write([]byte("\x03"))
		_ = terminal.Close()
		<-done
		<-read
	})
	return output
}

func (o *terminalOutput) Write(data []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	written, err := o.text.Write(data)

	if !o.answered && bytes.Contains(o.text.Bytes(), []byte(terminalQuery)) {
		o.answered = true
		// A closed terminal needs no answer.
		_, _ = o.input.WriteString(terminalAnswer)
	}
	return written, err
}

// contents returns the terminal output without escape sequences, so tests
// match the displayed text regardless of colors and cursor movement.
func (o *terminalOutput) contents() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return ansi.Strip(o.text.String())
}

func (o *terminalOutput) typeKeys(t *testing.T, keys string) {
	t.Helper()
	if _, err := o.input.WriteString(keys); err != nil {
		t.Fatal(err)
	}
}

func (o *terminalOutput) detach(ctx context.Context, t *testing.T) {
	t.Helper()
	o.typeKeys(t, "\x03")
	select {
	case err := <-o.done:
		if err != nil {
			t.Fatalf("detach terminal: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("terminal did not exit")
	}
}

func (o *terminalOutput) expect(ctx context.Context, t *testing.T, text string) {
	t.Helper()
	o.expectAfter(ctx, t, 0, text)
}

// expectConversation waits until the conversation of the worker on repository
// is open. Its one-line header starts with the worker's name, and only the
// selected worker has that header, so it proves which worker the keys act on.
func (o *terminalOutput) expectConversation(ctx context.Context, t *testing.T, repository string) {
	t.Helper()
	o.expect(ctx, t, "╭─ "+filepath.Base(repository)+" · ")
}

func (o *terminalOutput) expectAfter(ctx context.Context, t *testing.T, offset int, text string) {
	t.Helper()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()

	for {
		if strings.Contains(o.contents()[offset:], text) {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("terminal did not show %q:\n%s", text, o.contents())
		case <-tick.C:
		}
	}
}
