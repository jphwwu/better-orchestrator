package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func TestRenameDialogStripsColorsFromPastedName(t *testing.T) {
	m := testModel(50, 24)
	m = shortcut(m, tea.KeyF7)
	m = shortcut(m, tea.KeyCtrlU)
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Paste: true, Runes: []rune("\x1b[31mScout\x1b[0m")})
	lines := screen(next.(model))
	if !strings.HasPrefix(strings.TrimLeft(lines[3], "│ "), "Scout ") {
		t.Fatalf("pasted name was not rendered cleanly: %q", lines[3])
	}
}

func TestRenameDialogOpensByClickAndFitsTheTerminal(t *testing.T) {
	for _, width := range []int{120, 80, 50} {
		m := testModel(width, 24)
		x, y := footerButtonPosition(t, m, "help")
		m = click(m, x, y)
		x, y = find(t, m, "Rename the worker")
		m = click(m, x, y)
		find(t, m, "Rename worker")
		x, y = find(t, m, "Esc back")
		for _, line := range screen(m) {
			if lipgloss.Width(line) > width {
				t.Fatalf("%d-column rename dialog overflows: %q", width, line)
			}
		}
		m = click(m, x, y)
		footerButtonPosition(t, m, "help")
	}
}
