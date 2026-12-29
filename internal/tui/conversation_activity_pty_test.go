package tui

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestConversationActivityStaysVisibleInPTY(t *testing.T) {
	const child = "BO_TUI_CONVERSATION_ACTIVITY_PTY_CHILD"
	if os.Getenv(child) == "1" {
		runConversationActivityPTYChild(t)
		return
	}

	for _, size := range []pty.Winsize{{Cols: 80, Rows: 24}, {Cols: 120, Rows: 32}} {
		t.Run(fmt.Sprintf("%dx%d", size.Cols, size.Rows), func(t *testing.T) {
			updates, terminal, display, await := startConversationActivityPTY(t, child, size)
			send := func(input string, shown func(string) bool) {
				t.Helper()
				frame := display.frames
				if _, err := terminal.WriteString(input); err != nil {
					t.Fatal(err)
				}
				await(frame, input, shown)
			}
			contains := func(want string) func(string) bool {
				return func(screen string) bool { return strings.Contains(screen, want) }
			}
			const initial = "● working · Inspect step exited 1"
			const updated = "● working · Running the next step"
			await(0, "initial activity", contains(initial))
			send("\x0e", contains("› ▸ exec inspect"))
			send("\x0f", contains("Failure row 01"))
			send("keep this draft", contains("› keep this draft"))
			send("\x1b[6~", func(screen string) bool {
				return strings.Contains(screen, "Failure row ") && !strings.Contains(screen, "exec inspect")
			})

			before := display.text()
			for _, want := range []string{initial, "To scan", "› keep this draft"} {
				if !strings.Contains(before, want) {
					t.Fatalf("expanded step hides %q:\n%s", want, before)
				}
			}
			if strings.Contains(before, "✕ failed") {
				t.Fatalf("the running request shows a failure state:\n%s", before)
			}
			frame := display.frames
			if _, err := updates.Write([]byte{1}); err != nil {
				t.Fatal(err)
			}
			await(frame, "next step starts", contains(updated))
			after := display.text()
			afterLines := strings.Split(after, "\n")
			for row, line := range strings.Split(before, "\n") {
				if column := strings.Index(line, "Failure row "); column >= 0 &&
					!strings.HasSuffix(afterLines[row], line[column:]) {
					t.Fatalf("the viewport moved after the next step started:\nBefore:\n%s\nAfter:\n%s", before, after)
				}
			}

			for range 6 {
				before = display.text()
				if strings.Contains(before, "Result failed (exit 1)") {
					break
				}
				send("\x1b[6~", func(screen string) bool { return screen != before })
			}
			if screen := display.text(); !strings.Contains(screen, "Result failed (exit 1)") || !strings.Contains(screen, updated) {
				t.Fatalf("exit code and current activity are not both visible:\n%s", screen)
			}
			send("\x0f", contains("› ▸ exec inspect"))
			if screen := display.text(); strings.Contains(screen, "Failure row ") || !strings.Contains(screen, updated) {
				t.Fatalf("folding the step left output or hid current activity:\n%s", screen)
			}
			send("\x1b[B", contains("○ ready, read · Notes collected"))
			if screen := display.text(); !strings.Contains(screen, "To notes") ||
				strings.Contains(screen, updated) || strings.Contains(screen, "› keep this draft") {
				t.Fatalf("switching workers left the old conversation visible:\n%s", screen)
			}
			send("\x1b[A", contains(updated))
			if screen := display.text(); !strings.Contains(screen, "› keep this draft") || !strings.Contains(screen, "▸ exec inspect") {
				t.Fatalf("returning to the worker lost the draft or folded step:\n%s", screen)
			}
		})
	}
}

func startConversationActivityPTY(t *testing.T, child string, size pty.Winsize) (*os.File, *os.File, *probeDisplay, func(int, string, func(string) bool)) {
	t.Helper()
	reader, updates, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = updates.Close() })
	defer reader.Close()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestConversationActivityStaysVisibleInPTY$")
	cmd.Env = append(os.Environ(), child+"=1", "TERM=xterm-256color")
	cmd.ExtraFiles = []*os.File{reader}
	terminal, err := pty.StartWithSize(cmd, &size)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = terminal.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	output := make(chan []byte)
	go func() {
		defer close(output)
		buf := make([]byte, 8192)
		for {
			n, err := terminal.Read(buf)
			if n > 0 {
				select {
				case output <- slices.Clone(buf[:n]):
				case <-t.Context().Done():
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()

	display := newProbeDisplay()
	display.resize(size)
	await := func(frame int, phase string, shown func(string) bool) {
		t.Helper()
		timer := time.NewTimer(2 * time.Second)
		defer timer.Stop()
		for {
			select {
			case chunk, ok := <-output:
				if !ok {
					t.Fatalf("%s: PTY closed:\n%s", phase, display.text())
				}
				display.parser.Parse(chunk)
				if display.replies.Len() != 0 {
					if _, err := terminal.WriteString(display.replies.String()); err != nil {
						t.Fatalf("%s: reply to terminal query: %v", phase, err)
					}
					display.replies.Reset()
				}
				if display.frames > frame && shown(display.text()) {
					return
				}
			case <-timer.C:
				t.Fatalf("%s: expected screen did not appear:\n%s", phase, display.text())
			}
		}
	}
	return updates, terminal, display, await
}

func runConversationActivityPTYChild(t *testing.T) {
	m := newTerminalModel(t.Context())
	m.discovered, m.demo = true, &demoSession{}
	m.settings = &local.TUISettings{WorkerGrouping: local.GroupFlat}
	m.frame = &terminalFrame{}
	exit := 1
	var output strings.Builder
	for row := 1; row <= 65; row++ {
		fmt.Fprintf(&output, "Failure row %02d\n", row)
	}
	data := core.Snapshot{
		Workers: []core.Worker{
			{ID: "worker_scan", WorkerIdentity: core.WorkerIdentity{Name: "Scan"}, Role: "read-only", Status: "working",
				LatestActivity: "Inspect step exited 1", RequestIDs: []string{"scan"}, LatestRequestID: "scan"},
			{ID: "worker_notes", WorkerIdentity: core.WorkerIdentity{Name: "Notes"}, Role: "read-only", Status: "ready",
				LatestActivity: "Notes collected", RequestIDs: []string{"notes"}, LatestRequestID: "notes"},
		},
		Requests: map[string]core.Request{
			"scan": {Receipt: core.Receipt{WorkerID: "worker_scan", RequestID: "scan"}, Status: "working", Task: "Inspect the report.",
				ToolGroups: []core.ToolGroup{{TurnID: "turn", ItemID: "inspect", Kind: "exec", Call: "inspect",
					Status: "failed", ExitCode: &exit, Output: output.String()}}},
			"notes": {Receipt: core.Receipt{WorkerID: "worker_notes", RequestID: "notes"}, Status: "completed", ResultRead: true,
				Task: "Collect notes.", Reply: "The notes are ready."},
		},
	}
	const session = "conversation-probe"
	m.sessions = []sessionTab{{info: local.SessionInfo{ID: session, Label: "Local probe"}, data: data}}
	m.switchSession(session)
	program := terminalProgram(m)

	// Deliver an ordinary snapshot only after the parent has scrolled into the output.
	updates := os.NewFile(3, "snapshot updates")
	defer updates.Close()
	go func() {
		var signal [1]byte
		if _, err := io.ReadFull(updates, signal[:]); err != nil {
			return
		}
		workers := slices.Clone(data.Workers)
		workers[0].LatestActivity = "Running the next step"
		scan := data.Requests["scan"]
		scan.ToolGroups = slices.Concat(scan.ToolGroups, []core.ToolGroup{
			{TurnID: "turn", ItemID: "next", Kind: "exec", Call: "continue", Status: "running"},
		})
		next := core.Snapshot{Workers: workers, Requests: map[string]core.Request{"scan": scan, "notes": data.Requests["notes"]}}
		program.Send(snapshotMessage{sessionID: session, data: next})
	}()
	if _, err := program.Run(); err != nil {
		t.Fatal(err)
	}
}
