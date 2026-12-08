package tui

import (
	"slices"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

// bulkCloseModel lists two failed, one finished, one working and one
// unread-reply worker of one conversation, and one failed worker of another.
func bulkCloseModel(mode local.WorkerGrouping) model {
	m := testModel(120, 30)
	m.settings = &local.TUISettings{WorkerGrouping: mode}
	failedWorker := func(id, owner string) core.Worker {
		worker := closeTestWorker(id, id, "ready")
		worker.OwnerID, worker.OwnerLabel = owner, owner
		worker.LatestRequestID = "request-" + id
		return worker
	}
	m.data = core.Snapshot{
		Workers: []core.Worker{
			failedWorker("failed-a", "mine"), failedWorker("failed-b", "mine"), failedWorker("failed-other", "other"),
			closeTestWorker("finished", "Finished", "ready"), closeTestWorker("busy", "Busy", "working"),
		},
		Requests: map[string]core.Request{},
	}
	for _, id := range []string{"failed-a", "failed-b", "failed-other"} {
		m.data.Requests["request-"+id] = core.Request{Status: "failed", Error: "model rejected"}
	}
	for index := range m.data.Workers {
		if m.data.Workers[index].OwnerID == "release" {
			m.data.Workers[index].OwnerID, m.data.Workers[index].OwnerLabel = "mine", "mine"
		}
	}

	return m
}

func confirmWithService(t *testing.T, m model, service *sectionCloseService) model {
	t.Helper()
	m.closeConfirmation.client = service
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	return deliverSectionCloseCommands(next.(model), cmd)
}

func TestF1ClosesAFailedWorkerOnTheMainScreenAndTheInbox(t *testing.T) {
	for _, inbox := range []bool{false, true} {
		m := bulkCloseModel(local.GroupFlat)
		m.selected, m.inboxOpen = 0, inbox
		if _, _, failed := m.selectedFailedWorker(); !failed {
			t.Fatal("the selected worker is not failed")
		}
		find(t, m, "F1 close")

		m = shortcut(m, tea.KeyF1)
		find(t, m, "Close failed-a?")
		service := &sectionCloseService{}
		m = confirmWithService(t, m, service)
		if !slices.Equal(service.closed, []string{"failed-a"}) {
			t.Fatalf("inbox %v: close requests = %v", inbox, service.closed)
		}
	}
}

func TestCloseAllFailedClosesExactlyTheFailedWorkersOfTheSection(t *testing.T) {
	m := bulkCloseModel(local.GroupByConversation)
	m.selected = 0

	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlX})
	m = next.(model)
	find(t, m, "Close 2 failed workers in mine?")

	service := &sectionCloseService{}
	m = confirmWithService(t, m, service)
	slices.Sort(service.closed)
	if !slices.Equal(service.closed, []string{"failed-a", "failed-b"}) {
		t.Fatalf("close requests = %v, want both failed workers of the section", service.closed)
	}
	find(t, m, "Workers closed: 2")
}

func TestCloseAllFinishedClosesTheFinishedWorkersOfTheTab(t *testing.T) {
	m := bulkCloseModel(local.GroupFlat)
	m.selected = 3

	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}, Alt: true})
	m = next.(model)
	find(t, m, "Close 1 finished worker in better-orchestrator?")

	service := &sectionCloseService{}
	confirmWithService(t, m, service)
	if !slices.Equal(service.closed, []string{"finished"}) {
		t.Fatalf("close requests = %v, want [finished]", service.closed)
	}
}

func TestCloseAllFailedWithoutFailedWorkersOpensNoDialog(t *testing.T) {
	m := bulkCloseModel(local.GroupFlat)
	m.data.Workers = m.data.Workers[3:]
	m.selected = 0

	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlX})
	m = next.(model)
	if m.closeConfirmation != nil {
		t.Fatal("a dialog opened without a failed worker")
	}
	find(t, m, "No failed workers to close")
}
