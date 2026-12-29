package tui

import (
	"os"
	"slices"
	"testing"
	"time"

	"github.com/creack/pty"
)

// observePTY answers terminal queries and waits for a new frame matching
// each step. The caller owns the PTY and the child process.
func observePTY(t *testing.T, terminal *os.File, size pty.Winsize) (*probeDisplay, func(int, string, func(string) bool)) {
	t.Helper()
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
		timer := time.NewTimer(10 * time.Second)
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
	return display, await
}
