package tui

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/creack/pty"
)

// TestDecisionPTYLatency runs the real Bubble Tea terminal on a PTY with an
// in-memory session. It times each input until the expected screen content
// appears in the reconstructed terminal, including after resizes.
func TestDecisionPTYLatency(t *testing.T) {
	const child = "BO_TUI_DECISION_PTY_CHILD"
	if os.Getenv(child) == "1" {
		if err := runTerminal(decisionFixture(t.Context())); err != nil {
			t.Fatal(err)
		}
		return
	}

	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDecisionPTYLatency$")
	cmd.Env = append(os.Environ(), child+"=1", "TERM=xterm-256color")
	sizes := []pty.Winsize{{Cols: 80, Rows: 24}, {Cols: 115, Rows: 32}, {Cols: 60, Rows: 14}}
	terminal, err := pty.StartWithSize(cmd, &sizes[0])
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		_ = terminal.Close()
		_ = cmd.Process.Kill()
		<-done
	})

	output := make(chan []byte)
	go func() {
		defer close(output)
		buf := make([]byte, 8192)
		for {
			n, err := terminal.Read(buf)
			if n != 0 {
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
	display.resize(sizes[0])
	await := func(phase, want string, start time.Time, afterFrame int) time.Duration {
		t.Helper()
		timer := time.NewTimer(2 * time.Second)
		defer timer.Stop()
		for {
			select {
			case chunk, ok := <-output:
				if !ok {
					t.Fatalf("%s: PTY closed waiting for %q after %d frames:\n%s", phase, want, display.frames, display.text())
				}
				display.parser.Parse(chunk)
				if display.replies.Len() != 0 {
					if _, err := terminal.WriteString(display.replies.String()); err != nil {
						t.Fatalf("%s: reply to terminal query: %v", phase, err)
					}
					display.replies.Reset()
				}
				if display.frames > afterFrame && strings.Contains(display.text(), want) {
					return time.Since(start)
				}
			case <-timer.C:
				t.Fatalf("%s: PTY never showed %q after %d frames:\n%s", phase, want, display.frames, display.text())
			}
		}
	}
	await("initial screen", probeLongOutputEnd, time.Now(), display.frames)

	var latencies, resizes []time.Duration
	var draft, answer string
	for round := range 10 {
		size := sizes[round%len(sizes)]
		if round > 0 {
			phase := fmt.Sprintf("resize to %d×%d", size.Cols, size.Rows)
			display.resize(size)
			start, frame := time.Now(), display.frames
			if err := pty.Setsize(terminal, &size); err != nil {
				t.Fatal(err)
			}
			resizes = append(resizes, await(phase, probeLongOutputEnd, start, frame))
		}
		stamp := fmt.Sprintf("%02d", round)
		answerStamp := "q" + stamp
		draft += stamp
		for _, step := range []struct{ input, want string }{
			{stamp, "› " + draft},
			{"\x1bh", "All keys"},
			{"\x1b", "› " + draft},
			{"\x1bOS", "Worker question"},
			{answerStamp, "› " + answer + answerStamp},
			{"\x1b[17~", "Check · passed"},
			{"\x1b[21~", "Worktree changes"},
			{"\x1b", "› " + answer + answerStamp},
			{"\x1b", "› " + draft},
			{"!", "› " + draft + "!"},
		} {
			if step.input == "\x1b" && step.want == "› "+answer+answerStamp {
				// Return through Check before measuring the existing return to the answer.
				start, frame := time.Now(), display.frames
				if _, err := terminal.WriteString("\x1b"); err != nil {
					t.Fatal(err)
				}
				await("leave diff for check", "Check · passed", start, frame)
			}
			if strings.Contains(display.text(), step.want) {
				t.Fatalf("expected content %q was already on screen before input %q", step.want, step.input)
			}
			phase := fmt.Sprintf("round %d at %d×%d, input %q", round+1, size.Cols, size.Rows, step.input)
			start, frame := time.Now(), display.frames
			if _, err := terminal.Write([]byte(step.input)); err != nil {
				t.Fatal(err)
			}
			latencies = append(latencies, await(phase, step.want, start, frame))
		}
		draft += "!"
		answer += answerStamp
	}

	if _, err := terminal.WriteString("\x03"); err != nil {
		t.Fatal(err)
	}
	exit := time.NewTimer(2 * time.Second)
	defer exit.Stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("PTY child exit: %v", err)
		}
	case <-exit.C:
		t.Fatal("PTY child did not exit after Ctrl+C")
	}

	slices.Sort(latencies)
	if len(latencies) != 100 {
		t.Fatalf("measured %d inputs, want 100", len(latencies))
	}
	p95, slowest := latencies[94], latencies[99]
	t.Logf("%d inputs, p95 %v, max %v; %d resizes, max %v", len(latencies), p95, slowest, len(resizes), slices.Max(resizes))
	if p95 >= 100*time.Millisecond || slowest > 250*time.Millisecond {
		t.Fatalf("PTY latency exceeded target: p95 %v, max %v", p95, slowest)
	}
}

func TestDecisionPTYAnswersSplitStartupQueries(t *testing.T) {
	display := newProbeDisplay()
	display.resize(pty.Winsize{Cols: 80, Rows: 24})
	for _, chunk := range []string{"\x1b]11;", "?\x1b", "\\\x1b[", "6n"} {
		display.parser.Parse([]byte(chunk))
	}
	const replies = "\x1b]11;rgb:0000/0000/0000\x1b\\\x1b[1;1R"
	if got := display.replies.String(); got != replies || display.frames != 0 {
		t.Fatalf("startup queries produced %q and %d frames, want %q and no frame", got, display.frames, replies)
	}
	display.parser.Parse([]byte("\x1b[HVisible content\x1b[24;H"))
	if display.frames != 1 || !strings.Contains(display.text(), "Visible content") {
		t.Fatal("the first rendered frame was missed")
	}
}

// probeDisplay reconstructs the alternate screen and answers terminal
// queries that would otherwise block the renderer during startup.
type probeDisplay struct {
	lines   [][]rune
	x, y    int
	width   int
	frames  int
	parser  *ansi.Parser
	replies strings.Builder
}

func newProbeDisplay() *probeDisplay {
	d := &probeDisplay{parser: ansi.NewParser()}
	d.parser.SetHandler(ansi.Handler{
		Print: func(r rune) {
			if d.x < d.width {
				d.lines[d.y][d.x] = r
			}
			d.x += ansi.StringWidth(string(r))
		},
		Execute: func(control byte) {
			switch control {
			case '\r':
				d.x = 0
			case '\n':
				d.y = min(d.y+1, len(d.lines)-1)
			}
		},
		HandleCsi: d.handleCSI,
		HandleOsc: func(command int, payload []byte) {
			// Termenv probes the background color before the first frame.
			if command == 11 && string(payload) == "11;?" {
				d.replies.WriteString("\x1b]11;rgb:0000/0000/0000\x1b\\")
			}
		},
	})
	return d
}

func (d *probeDisplay) resize(size pty.Winsize) {
	d.x, d.y, d.width = 0, 0, int(size.Cols)
	d.lines = make([][]rune, int(size.Rows))
	for i := range d.lines {
		d.lines[i] = make([]rune, d.width)
	}
}

func (d *probeDisplay) handleCSI(command ansi.Cmd, params ansi.Params) {
	first, _, _ := params.Param(0, 0)
	switch command.Final() {
	case 'n':
		if first == 6 && command.Prefix() == 0 {
			d.replies.WriteString(ansi.CursorPositionReport(d.y+1, min(d.x+1, d.width)))
		}
	case 'H', 'f':
		column, _, _ := params.Param(1, 1)
		d.x, d.y = max(0, column-1), min(max(0, first-1), len(d.lines)-1)
		if first == len(d.lines) {
			d.frames++
		}
	case 'J':
		switch first {
		case 0:
			clear(d.lines[d.y][min(d.x, d.width):])
			for _, line := range d.lines[d.y+1:] {
				clear(line)
			}
		case 2:
			for _, line := range d.lines {
				clear(line)
			}
		}
	case 'K':
		switch first {
		case 0:
			clear(d.lines[d.y][min(d.x, d.width):])
		case 2:
			clear(d.lines[d.y])
		}
	}
}

func (d *probeDisplay) text() string {
	var result strings.Builder
	for _, line := range d.lines {
		for _, r := range line {
			if r == 0 {
				r = ' '
			}
			result.WriteRune(r)
		}
		result.WriteByte('\n')
	}
	return result.String()
}
