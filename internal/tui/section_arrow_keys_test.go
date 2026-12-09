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

func TestUpStopsAtEveryHeaderWithWorkersAndSkipsEmptyOnes(t *testing.T) {
	m := workerSectionsModel(80, 40)
	m.settings = &local.TUISettings{WorkerGrouping: local.GroupByState}
	for id, request := range m.data.Requests {
		request.ResultRead = true
		m.data.Requests[id] = request
	}
	m.reconcileWorkerSections()

	sections := m.workerSections()
	populated, empty := 0, 0
	for _, section := range sections {
		if len(section.workers) == 0 {
			empty++
		} else {
			populated++
		}
	}
	if populated != 2 || empty != 1 {
		t.Fatalf("fixture has %d populated and %d empty sections, want two and one", populated, empty)
	}

	m.selectWorker(len(m.data.Workers) - 1)
	headers := 0
	for range 3 * len(m.data.Workers) {
		before := m.currentListSelection()
		m = shortcut(m, tea.KeyUp)
		if m.currentListSelection() == before {
			break
		}
		if m.focusedSection == nil {
			continue
		}

		headers++
		for _, section := range sections {
			if section.key == *m.focusedSection && len(section.workers) == 0 {
				t.Fatalf("Up stopped at the empty section %q", section.label)
			}
		}
	}
	if headers != populated {
		t.Fatalf("Up stopped at %d headers, want %d", headers, populated)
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
