package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

// focusFirstHeader selects the header of the first section with Up from its
// first worker.
func focusFirstHeader(t *testing.T, m model) model {
	t.Helper()
	m = shortcut(m, tea.KeyUp)
	if m.focusedSection == nil || m.focusedSection.value != "first" || m.hasSelectedWorker() {
		t.Fatal("Up above the first worker did not focus the section header")
	}

	return m
}

func TestArrowKeysFoldAndUnfoldTheFocusedSection(t *testing.T) {
	m := workerSectionsModel(80, 40)
	m.selectWorker(workerIndexByID(m, "unread"))
	m = focusFirstHeader(t, m)
	key := *m.focusedSection
	find(t, m, "▌▾ First")

	m = shortcut(m, tea.KeyRight)
	if m.foldedSections[key] || m.focusedSection == nil || *m.focusedSection != key {
		t.Fatal("Right on an unfolded section changed it or the selection")
	}

	m = shortcut(m, tea.KeyLeft)
	if !m.foldedSections[key] || m.focusedSection == nil || *m.focusedSection != key || m.hasSelectedWorker() {
		t.Fatal("Left did not fold the section and keep the header selected")
	}
	find(t, m, "▌▸ First")

	m = shortcut(m, tea.KeyLeft)
	if !m.foldedSections[key] || m.focusedSection == nil || *m.focusedSection != key {
		t.Fatal("Left on a folded section changed it or the selection")
	}

	m = shortcut(m, tea.KeyRight)
	if m.foldedSections[key] || m.focusedSection == nil || *m.focusedSection != key || m.hasSelectedWorker() {
		t.Fatal("Right did not unfold the section and keep the header selected")
	}
	find(t, m, "▌▾ First")

	m = shortcut(m, tea.KeyDown)
	if !m.hasSelectedWorker() || m.data.Workers[m.selected].ID != "unread" {
		t.Fatal("Down from the unfolded header did not select the section's first worker")
	}
}

func TestArrowKeysMoveTheDraftCursorWithAWorkerSelectedInEveryView(t *testing.T) {
	for _, mode := range []local.WorkerGrouping{local.GroupByRun, local.GroupByState, local.GroupFlat} {
		t.Run(string(mode), func(t *testing.T) {
			m := workerSectionsModel(80, 40)
			m.settings = &local.TUISettings{WorkerGrouping: mode}
			m.reconcileWorkerSections()
			if !m.hasSelectedWorker() {
				m.selectWorker(0)
			}
			id := m.data.Workers[m.selected].ID
			for _, r := range "abc" {
				next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
				m = next.(model)
			}

			m = shortcut(m, tea.KeyLeft)
			m = shortcut(m, tea.KeyLeft)
			if got := m.drafts[id].cursor; got != 1 {
				t.Fatalf("cursor after two Left = %d, want 1", got)
			}
			m = shortcut(m, tea.KeyRight)
			if got := m.drafts[id].cursor; got != 2 {
				t.Fatalf("cursor after Right = %d, want 2", got)
			}
			if len(m.foldedSections) != 0 {
				t.Fatal("an arrow key with a worker selected folded a section")
			}
		})
	}
}

func TestFooterAndHelpNameArrowKeysForSections(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			m := workerSectionsModel(120, 40)
			m.keys = notationFor(platform)
			if strings.Contains(strings.Join(screen(m), "\n"), "←/→ fold") {
				t.Fatal("the footer shows the arrow keys with a worker selected")
			}

			m.selectWorker(workerIndexByID(m, "unread"))
			m = focusFirstHeader(t, m)
			if !strings.Contains(strings.Join(screen(m), "\n"), "←/→ fold") {
				t.Fatalf("footer lacks the arrow keys with a header focused:\n%s", strings.Join(screen(m), "\n"))
			}

			m.openHelp()
			text := strings.Join(screen(m), "\n")
			if !helpShows(text, "←/→", "Fold or unfold") {
				t.Fatalf("key help lacks the arrow keys for sections:\n%s", text)
			}
		})
	}
}

func workerIndexByID(m model, id string) int {
	for index, worker := range m.data.Workers {
		if worker.ID == id {
			return index
		}
	}

	return -1
}
