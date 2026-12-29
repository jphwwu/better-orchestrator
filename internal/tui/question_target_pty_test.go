package tui

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
)

func TestF4QuestionTargetIsVisibleInPTY(t *testing.T) {
	const child = "BO_TUI_QUESTION_TARGET_PTY_CHILD"
	if os.Getenv(child) == "1" {
		if err := runTerminal(questionTargetFixture(t.Context())); err != nil {
			t.Fatal(err)
		}
		return
	}

	for _, size := range []pty.Winsize{{Cols: 80, Rows: 24}, {Cols: 120, Rows: 32}} {
		t.Run(fmt.Sprintf("%dx%d", size.Cols, size.Rows), func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestF4QuestionTargetIsVisibleInPTY$")
			cmd.Env = append(os.Environ(), child+"=1", "TERM=xterm-256color", "NO_COLOR=1")
			terminal, err := pty.StartWithSize(cmd, &size)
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
			display.resize(size)
			step := func(input string, matches func(string) bool) {
				t.Helper()
				frame := display.frames
				if input != "" {
					if _, err := terminal.WriteString(input); err != nil {
						t.Fatal(err)
					}
				}
				timer := time.NewTimer(2 * time.Second)
				defer timer.Stop()
				for {
					select {
					case chunk, ok := <-output:
						if !ok {
							t.Fatalf("PTY closed after %q:\n%s", input, display.text())
						}
						display.parser.Parse(chunk)
						if display.replies.Len() != 0 {
							if _, err := terminal.WriteString(display.replies.String()); err != nil {
								t.Fatal(err)
							}
							display.replies.Reset()
						}
						if display.frames > frame {
							view := display.text()
							if strings.Contains(view, questionPrivateDraft) {
								t.Fatal("the terminal displayed a secret answer")
							}
							if matches(view) {
								return
							}
						}
					case <-timer.C:
						t.Fatalf("PTY did not show the expected screen after %q:\n%s", input, display.text())
					}
				}
			}

			const title = "Worker question · Tempo"
			masked := strings.Repeat("•", len(questionPrivateDraft))
			form := func(session, task, prompt string) func(string) bool {
				return func(view string) bool {
					return strings.Contains(view, title+" · "+task) && strings.Contains(view, "Session "+session+" · "+questionSessionLabel) &&
						strings.Contains(view, "Request "+questionRequestID) && strings.Contains(view, "Question "+questionFirstID) &&
						strings.Contains(view, prompt) && !strings.Contains(view, questionPrivateTask)
				}
			}
			inbox := func(view string) bool {
				return strings.Contains(view, "F4 answer") && !strings.Contains(view, title)
			}

			step("", inbox)
			step("\x1bOS", form(questionSessionA, questionTaskA, probeQuestionStart)) // F4
			step("\x1b[6~", form(questionSessionA, questionTaskA, probeQuestionEnd))  // Page Down
			step(questionPrivateDraft, form(questionSessionA, questionTaskA, masked))
			step("\x1b", inbox)
			step("\t\x1bOS", form(questionSessionB, questionTaskB, probeQuestionStart)) // Tab, F4
			if strings.Contains(display.text(), masked) {
				t.Fatal("the second session displays the first session's draft")
			}
			step("\x1bOR", form(questionSessionA, questionTaskA, masked)) // F3 switches directly to the oldest decision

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
		})
	}
}
