package tui

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// Option+Backspace arrives as Alt+Backspace (Escape, Delete), and terminals
// send Command+Backspace as Ctrl+U, the line kill of a shell.
var (
	deleteWordKey = tea.KeyMsg{Type: tea.KeyBackspace, Alt: true}
	deleteLineKey = tea.KeyMsg{Type: tea.KeyCtrlU}
)

func TestOptionBackspaceDeletesTheWordBeforeTheCursor(t *testing.T) {
	m := testModel(160, 30)
	m = typeText(m, "please check  the tests ")

	m, _ = keyOf(m, deleteWordKey)
	if got := string(m.drafts["w1"].text); got != "please check  the " {
		t.Fatalf("after one word delete = %q", got)
	}
	m, _ = keyOf(m, deleteWordKey)
	m, _ = keyOf(m, deleteWordKey)
	if got := string(m.drafts["w1"].text); got != "please " {
		t.Fatalf("after three word deletes = %q", got)
	}
}

func TestCommandBackspaceDeletesEverythingBeforeTheCursor(t *testing.T) {
	m := testModel(160, 30)
	m = typeText(m, "first draft")
	m, _ = keyOf(m, tea.KeyMsg{Type: tea.KeyLeft})
	m, _ = keyOf(m, tea.KeyMsg{Type: tea.KeyLeft})

	m, _ = keyOf(m, deleteLineKey)
	draft := m.drafts["w1"]
	if string(draft.text) != "ft" || draft.cursor != 0 {
		t.Fatalf("draft = %q, cursor %d; want \"ft\" at 0", string(draft.text), draft.cursor)
	}
}

// With an empty draft, Ctrl+U still scrolls the conversation, as PgUp does;
// while the worker details are open it scrolls them, not the draft.
func TestCtrlUScrollsWhileTheDraftIsEmpty(t *testing.T) {
	m := testModel(160, 10)
	paged, _ := keyOf(m, tea.KeyMsg{Type: tea.KeyPgUp})
	if paged.offset == 0 {
		t.Fatal("the fixture does not scroll; make the terminal shorter")
	}

	scrolled, _ := keyOf(m, deleteLineKey)
	if scrolled.offset != paged.offset {
		t.Fatalf("Ctrl+U scrolled to %d, PgUp to %d", scrolled.offset, paged.offset)
	}

	m = typeText(m, "keep this")
	m, _ = keyOf(m, ctrlDetailsKey)
	if !m.detailOpen() {
		t.Fatal("the details did not open")
	}
	m, _ = keyOf(m, deleteLineKey)
	if got := string(m.drafts["w1"].text); got != "keep this" {
		t.Fatalf("Ctrl+U with the details open edited the draft: %q", got)
	}
}

var ctrlDetailsKey = tea.KeyMsg{Type: tea.KeyCtrlE}
