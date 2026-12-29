package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestEmptySetupCopiesPreviewSeparatelyFromClaudeRegistration(t *testing.T) {
	for _, test := range []struct {
		name          string
		width, height int
		mac           bool
		check         string
	}{
		{"macOS 80x24", 80, 24, true, ` --check "test -s HELLO.md"`},
		{"macOS 110x30", 110, 30, true, ` --check "test -s HELLO.md"`},
		{"Linux 80x24", 80, 24, false, ""},
		{"Linux 110x30", 110, 30, false, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", t.TempDir())
			m := startModel(t.Context(), "", nil)
			m.width, m.height = test.width, test.height
			m.discovered = true
			m.inboxOpen = !test.mac // The setup can open over the saved Inbox screen.
			m.keys = keyNotation{mac: test.mac}
			m.executable = "/a long installation directory with spaces and an apostrophe in Jamie's folder/bin/better-orchestrator"
			const path = `'/a long installation directory with spaces and an apostrophe in Jamie'\''s folder/bin/better-orchestrator'`
			var copied []string
			m.clipboard = fakeClipboard(&copied, false, nil)

			find(t, m, m.keys.ctrl("P")+" Copy preview")
			find(t, m, m.keys.ctrl("W")+" Copy Claude Code command")
			find(t, m, "BO_BIN='/a long installation")
			if test.width == 80 && strings.Contains(strings.Join(screen(m), "\n"), "BO_BIN="+path) {
				t.Fatal("expected the executable assignment to wrap")
			}
			m, cmd := pressKeyType(m, tea.KeyEnter)
			if cmd != nil || len(copied) != 0 {
				t.Fatal("setup scheduled work without a copy shortcut")
			}

			m, cmd = pressKeyType(m, tea.KeyCtrlP)
			if cmd == nil {
				t.Fatal("Ctrl+P did not schedule a copy")
			}
			next, _ := m.Update(cmd())
			m = next.(model)
			find(t, m, "Direct CLI preview copied")
			want := `BO_BIN=` + path + `; "$BO_BIN" start --preview --runtime codex --role writing --repo "$PWD"` +
				test.check + ` --task "Write HELLO.md and commit it"`
			if len(copied) != 1 || copied[0] != want {
				t.Fatalf("copied %q, want %q", copied, want)
			}

			m = copyReply(t, m)
			find(t, m, "Claude Code command copied")
			if len(copied) != 2 || copied[1] != m.claudeRegistration() {
				t.Fatalf("Ctrl+W did not copy the full Claude Code registration: %q", copied)
			}
		})
	}
}

func TestEmptySetupOffersManualPreviewWhenClipboardIsUnavailable(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", t.TempDir())
	m := startModel(t.Context(), "", nil)
	m.discovered = true
	m.clipboard = terminalClipboard(nil)
	m, cmd := pressKeyType(m, tea.KeyCtrlP)
	if cmd == nil {
		t.Fatal("Ctrl+P did not schedule a copy")
	}
	next, _ := m.Update(cmd())
	find(t, next.(model), "Preview copy failed. Type the displayed command by hand.")
}
