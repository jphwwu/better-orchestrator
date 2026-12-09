package tui

import (
	"slices"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

// withoutWorker applies a snapshot in which the worker is gone.
func withoutWorker(m model, id string) model {
	data := m.data
	data.Workers = slices.DeleteFunc(slices.Clone(data.Workers), func(w core.Worker) bool { return w.ID == id })
	m.applySnapshot(data)
	return m
}

func selectedID(m model) string {
	if !m.hasSelectedWorker() {
		return ""
	}

	return m.data.Workers[m.selected].ID
}

func selectByID(t *testing.T, m model, id string) model {
	t.Helper()
	index := slices.IndexFunc(m.data.Workers, func(w core.Worker) bool { return w.ID == id })
	if index < 0 {
		t.Fatalf("no worker %q", id)
	}

	m.selectWorker(index)
	return m
}

// closeInARow selects start, then closes the selected worker once per
// expected ID and checks the selection after each close.
func closeInARow(t *testing.T, m model, start string, want ...string) model {
	t.Helper()
	m = selectByID(t, m, start)
	for step, id := range want {
		m = withoutWorker(m, selectedID(m))
		if got := selectedID(m); got != id {
			t.Fatalf("selection after close %d = %q, want %q", step+1, got, id)
		}
	}

	return m
}

func TestClosingThreeWorkersInARowFollowsTheScreenOrder(t *testing.T) {
	// Screen order: unread, w1, younger-working, older-ready, younger-ready | w2 | unowned.
	// Start order: w1, w2, unowned, younger-working, older-ready, unread, younger-ready.
	m := workerSectionsModel(120, 40)
	closeInARow(t, m, "w1", "younger-working", "older-ready", "younger-ready")
	closeInARow(t, m, "younger-ready", "w2", "unowned")
}

func TestClosingTheLastWorkerSelectsTheOneAboveAndTheOnlyOneNone(t *testing.T) {
	m := workerSectionsModel(120, 40)
	closeInARow(t, m, "unowned", "w2", "younger-ready", "older-ready")

	one := testModel(120, 30)
	one.data.Workers = one.data.Workers[:1]
	one = selectByID(t, one, "w1")
	one = withoutWorker(one, "w1")
	if one.hasSelectedWorker() {
		t.Fatalf("selection after closing the only worker = %d", one.selected)
	}
}

func TestSelectionAfterClosingFollowsEveryGroupingView(t *testing.T) {
	for _, mode := range []local.WorkerGrouping{local.GroupByConversation, local.GroupByRun, local.GroupByState, local.GroupFlat} {
		t.Run(string(mode), func(t *testing.T) {
			m := workerSectionsModel(120, 40)
			m.data.Workers[0].RunLabel, m.data.Workers[3].RunLabel = "b", "a"
			m.data.Workers[4].RunLabel, m.data.Workers[5].RunLabel = "a", "b"
			m.settings = &local.TUISettings{WorkerGrouping: mode}

			var order []string
			for _, item := range m.workerListItems() {
				if item.selection.kind == workerRow {
					order = append(order, m.data.Workers[item.index].ID)
				}
			}
			if len(order) != len(m.data.Workers) {
				t.Fatalf("screen order = %v", order)
			}
			if mode != local.GroupFlat && slices.Equal(order, workerIDs(m)) {
				t.Fatalf("screen order equals start order: %v", order)
			}

			// Close from the middle of the screen order downwards, then the last.
			m = closeInARow(t, m, order[2], order[3], order[4], order[5])
			last := order[len(order)-1]
			m = selectByID(t, m, last)
			m = withoutWorker(m, last)
			if got := selectedID(m); got != order[len(order)-2] {
				t.Fatalf("selection after closing the last = %q, want %q", got, order[len(order)-2])
			}
		})
	}
}

func TestSelectionAfterClosingSkipsFoldedSections(t *testing.T) {
	m := workerSectionsModel(120, 40)
	// Fold the "unowned" conversation after "second": closing the worker
	// above it must skip the folded section, as the arrow key does, and fall
	// back to the worker above.
	m = selectByID(t, m, "w2")
	m.foldedSections = map[workerSectionKey]bool{
		{sessionID: m.current, mode: local.GroupByConversation, value: ""}: true,
	}
	m = withoutWorker(m, "w2")
	if got := selectedID(m); got != "younger-ready" {
		t.Fatalf("selection = %q, want younger-ready", got)
	}

	// A folded section in the middle is skipped when going down.
	m = workerSectionsModel(120, 40)
	m = selectByID(t, m, "younger-ready")
	m.foldedSections = map[workerSectionKey]bool{
		{sessionID: m.current, mode: local.GroupByConversation, value: "second"}: true,
	}
	m = withoutWorker(m, "younger-ready")
	if got := selectedID(m); got != "unowned" {
		t.Fatalf("selection = %q, want unowned", got)
	}
}

func TestSelectionFollowsAWorkerThatOnlyChangesPlace(t *testing.T) {
	m := workerSectionsModel(120, 40)
	m = selectByID(t, m, "younger-working")
	data := m.data
	data.Workers = slices.Clone(data.Workers)
	index := slices.IndexFunc(data.Workers, func(w core.Worker) bool { return w.ID == "younger-working" })
	data.Workers[index].Status = "ready"
	m.applySnapshot(data)
	if got := selectedID(m); got != "younger-working" {
		t.Fatalf("selection = %q after a state change", got)
	}
}

func TestInboxSelectionAfterClosingFollowsTheTable(t *testing.T) {
	// Without the filter the rows are in start order:
	// w1, w2, unowned, younger-working, older-ready, unread, younger-ready.
	m := workerSectionsModel(120, 40)
	m.inboxOpen = true
	closeInARow(t, m, "w2", "unowned", "younger-working", "older-ready")
	closeInARow(t, m, "younger-ready", "unread", "older-ready", "younger-working")

	// With the filter the rows are the workers that need reading: w1, w2
	// (an unread result), younger-working and unread.
	m.inboxNeedsReading = true
	closeInARow(t, m, "w1", "w2", "younger-working", "unread")
	closeInARow(t, m, "unread", "younger-working", "w2", "w1")
}

func TestSelectionMovesToTheWorkerBelowWhenScopeHidesTheSelectedOne(t *testing.T) {
	m := discoverScoped(t, scopedModel(t))
	m = shortcut(m, tea.KeyF12)
	if got := workerIDs(m); !slices.Equal(got, []string{"wa", "wb", "wl"}) {
		t.Fatalf("unscoped workers = %v", got)
	}

	m = selectByID(t, m, "wb")
	m = shortcut(m, tea.KeyF12)
	// The working wb is listed first, so wa is shown below it.
	if got := selectedID(m); got != "wa" {
		t.Fatalf("selection after scope hid wb = %q (workers %v), want wa", got, workerIDs(m))
	}
}
