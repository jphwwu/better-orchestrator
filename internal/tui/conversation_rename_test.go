package tui

import (
	"context"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

type fakeConversationRenamer struct {
	ownerID, label string
}

func (f *fakeConversationRenamer) RenameConversation(_ context.Context, ownerID, label string) (string, error) {
	f.ownerID, f.label = ownerID, label
	return "Stored " + label, nil
}

func TestF7OnAConversationHeaderRenamesTheConversation(t *testing.T) {
	m := sectionCloseModel(100, 24, local.GroupByConversation)
	m = shortcut(m, tea.KeyCtrlG)
	m = shortcut(m, tea.KeyF7)

	find(t, m, "Rename conversation")
	find(t, m, "Release conversation")
	if m.rename == nil || m.rename.ownerID != "release" {
		t.Fatalf("rename dialog = %+v, want one for the conversation release", m.rename)
	}

	m = shortcut(m, tea.KeyCtrlU)
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("Release audit")})
	m = next.(model)
	m = shortcut(m, tea.KeyTab)
	if m.rename.editingRunLabel {
		t.Fatal("Tab moved to a run label field that a conversation does not have")
	}

	if strings.Contains(strings.Join(screen(m), "\n"), "field") {
		t.Fatal("the conversation dialog offers a field switch")
	}

	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(model)
	if cmd == nil || !m.rename.pending {
		t.Fatal("Enter did not save the conversation label")
	}
	find(t, m, "Saving label…")

	service := &fakeConversationRenamer{}
	result := renameConversation(t.Context(), service, m.rename)()
	if service.ownerID != "release" || service.label != "Release audit" {
		t.Fatalf("renamed %q to %q, want release to Release audit", service.ownerID, service.label)
	}

	next, _ = m.Update(result)
	if next.(model).rename != nil {
		t.Fatal("dialog stays open after the rename")
	}
	find(t, next.(model), "Conversation renamed to Stored Release audit")
}

func TestConversationRenameDialogCapsTheLabel(t *testing.T) {
	m := sectionCloseModel(100, 24, local.GroupByConversation)
	m = shortcut(m, tea.KeyCtrlG)
	m = shortcut(m, tea.KeyF7)
	m = shortcut(m, tea.KeyCtrlU)

	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Paste: true, Runes: []rune(strings.Repeat("x", 100))})
	if got := len(next.(model).rename.text); got != 60 {
		t.Fatalf("label holds %d characters, want 60", got)
	}
}

func TestF7OnAWorkerStillRenamesTheWorker(t *testing.T) {
	m := sectionCloseModel(100, 24, local.GroupByConversation)
	m = shortcut(m, tea.KeyF7)

	if m.rename == nil || m.rename.ownerID != "" || m.rename.workerID != "alpha" {
		t.Fatalf("rename dialog = %+v, want the worker alpha", m.rename)
	}
}

func TestF7OnARunHeaderDoesNotOpenTheWorkerDialog(t *testing.T) {
	m := sectionCloseModel(100, 24, local.GroupByRun)
	m = shortcut(m, tea.KeyCtrlG)
	m = shortcut(m, tea.KeyF7)

	if m.rename != nil {
		t.Fatalf("rename dialog = %+v on a run header", m.rename)
	}
}
