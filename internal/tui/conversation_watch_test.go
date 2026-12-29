package tui

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestTUIReportsOnlyTheFocusedWorkerConversation(t *testing.T) {
	m := testModel(100, 25)
	m.ctx = t.Context()
	m.conversation = &conversationWatch{}
	m.client = local.UserClientFor(m.sessions[0].info)

	for _, step := range []struct {
		message tea.Msg
		worker  string
	}{
		{tea.WindowSizeMsg{Width: 100, Height: 25}, "w1"},
		{tea.BlurMsg{}, ""},
		{tea.FocusMsg{}, "w1"},
		{tea.KeyMsg{Type: tea.KeyDown}, "w2"},
		{tea.KeyMsg{Type: tea.KeyF9}, ""},
		{tea.KeyMsg{Type: tea.KeyEsc}, "w2"},
		// The Inbox shows the selected worker's conversation too.
		{tea.KeyMsg{Type: tea.KeyCtrlL}, "w2"},
		{tea.KeyMsg{Type: tea.KeyUp}, "w1"},
		{tea.KeyMsg{Type: tea.KeyF9}, ""},
	} {
		next, _ := m.Update(step.message)
		m = next.(model)
		if got := m.conversation.workerID; got != step.worker {
			t.Fatalf("after %v the TUI reports %q, want %q", step.message, got, step.worker)
		}
	}
}

func TestUpdateKeepsTheWatchAcrossUnrelatedMessages(t *testing.T) {
	m := testModel(100, 25)
	m.ctx = t.Context()
	m.conversation = &conversationWatch{}
	m.client = local.UserClientFor(m.sessions[0].info)

	next, start := m.Update(tea.FocusMsg{})
	m = next.(model)
	if start == nil {
		t.Fatal("focusing the conversation did not start a watch")
	}
	next, duplicate := m.Update(tea.FocusMsg{})
	if duplicate != nil || next.(model).conversation.workerID != "w1" {
		t.Fatal("a second focus event started another watch for the same conversation")
	}
	m.Update(tea.BlurMsg{})
}

func TestCompactStopsReportingAVisibleConversationInOnlyItsWindow(t *testing.T) {
	makeWindow := func() model {
		m := testModel(120, 32)
		m.ctx = t.Context()
		m.client = local.UserClientFor(m.sessions[0].info)
		m.conversation = &conversationWatch{}
		next, _ := m.Update(tea.FocusMsg{})
		return next.(model)
	}
	first, second := makeWindow(), makeWindow()
	first, _ = keyOf(first, compactKey())
	if first.conversation.workerID != "" || second.conversation.workerID != "w1" || second.compactShown() {
		t.Fatal("opening the compact list did not release only its own conversation watch")
	}
	first, cmd := keyOf(first, compactKey())
	if first.conversation.workerID != "w1" || cmd == nil {
		t.Fatal("returning to chat did not resume watching the same worker")
	}
}
