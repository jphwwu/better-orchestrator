package tui

import (
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

// bulkCloseModel lists two failed, one finished, one unread-reply and one
// working worker of one conversation, and one failed worker of another.
func bulkCloseModel(mode local.WorkerGrouping) model {
	m := testModel(120, 30)
	m.sessions[0].info.Shared = true
	m.settings = &local.TUISettings{WorkerGrouping: mode}
	failedWorker := func(id, owner string) core.Worker {
		worker := closeTestWorker(id, id, "ready")
		worker.OwnerID, worker.OwnerLabel = owner, owner
		worker.LatestRequestID = "request-" + id
		return worker
	}
	unread := closeTestWorker("unread", "Unread", "ready")
	unread.RequestIDs = []string{"request-unread"}
	m.data = core.Snapshot{
		Workers: []core.Worker{
			failedWorker("failed-a", "release"), failedWorker("failed-b", "release"), failedWorker("failed-other", "other"),
			closeTestWorker("finished", "Finished", "ready"), unread, closeTestWorker("busy", "Busy", "working"),
		},
		Requests: map[string]core.Request{
			"request-unread": {Status: "completed", Reply: "Done"},
		},
	}
	for _, id := range []string{"failed-a", "failed-b", "failed-other"} {
		m.data.Requests["request-"+id] = core.Request{Status: "failed", Error: "model rejected"}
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
	find(t, m, "Close 2 failed workers in Release conversation?")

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
	m.height = 40

	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}, Alt: true})
	m = next.(model)
	find(t, m, "Close 2 finished workers in better-orchestrator?")
	find(t, m, "! Unread reply")

	service := &sectionCloseService{}
	confirmWithService(t, m, service)
	slices.Sort(service.closed)
	if !slices.Equal(service.closed, []string{"finished", "unread"}) {
		t.Fatalf("close requests = %v, want [finished unread]", service.closed)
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

func TestBulkCloseSkipsAWorkerThatGotWorkAfterTheSnapshot(t *testing.T) {
	m := bulkCloseModel(local.GroupByConversation)
	m.selected = 0

	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlX})
	m = next.(model)
	find(t, m, "Close 2 failed workers")

	// The dialog has not seen the new request yet: the service refuses.
	service := &sectionCloseService{busy: map[string]bool{"failed-b": true}}
	m = confirmWithService(t, m, service)
	if !slices.Equal(service.closed, []string{"failed-a"}) {
		t.Fatalf("close requests = %v, want only the idle worker", service.closed)
	}
	find(t, m, "Workers closed: 1")
	find(t, m, "1 skipped, no longer idle")
}

func TestBulkCloseInTheInboxIgnoresTheSelectionOfTheHiddenList(t *testing.T) {
	m := bulkCloseModel(local.GroupByConversation)
	m.selected = 0
	m = shortcut(m, tea.KeyCtrlG)
	if m.focusedSection == nil {
		t.Fatal("the section header is not selected")
	}
	m.inboxOpen = true

	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlX})
	m = next.(model)
	find(t, m, "Close 3 failed workers in better-orchestrator?")
}

func TestFooterKeepsChangesAndMainWhenCloseIsOffered(t *testing.T) {
	m := bulkCloseModel(local.GroupFlat)
	m.data.Workers[0].Worktree = &core.Worktree{Path: "/tmp/tree", Branch: "worker/a"}
	m.selected = 0
	if keys := footerKeys(m); keys > footerKeyLimit {
		t.Fatalf("footer shows %d keys", keys)
	}
	for _, want := range []string{"F10 changes", "retry"} {
		if !strings.Contains(footerText(m), want) {
			t.Errorf("main footer lacks %q: %s", want, footerText(m))
		}
	}

	// Without attention anywhere, close takes the free slot after changes.
	m.sessions = m.sessions[:1]
	for id, request := range m.data.Requests {
		request.ResultRead = true
		m.data.Requests[id] = request
	}
	if !strings.Contains(footerText(m), "F1 close") || !strings.Contains(footerText(m), "F10 changes") {
		t.Errorf("main footer lacks close or changes: %s", footerText(m))
	}

	m.inboxOpen = true
	for _, want := range []string{"Ctrl+L main", "Ctrl+F", "F10 changes"} {
		if !strings.Contains(footerText(m), want) {
			t.Errorf("Inbox footer lacks %q: %s", want, footerText(m))
		}
	}
}
