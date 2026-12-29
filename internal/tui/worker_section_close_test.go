package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

type sectionCloseService struct {
	previews      map[string]core.CleanupPreview
	previewErrors map[string]error
	inspected     []string
	closeErrors   map[string]error
	closeResults  map[string]core.CloseResult
	closed        []string
	busy          map[string]bool
}

func (s *sectionCloseService) PreviewCleanup(_ context.Context, workerID string) (core.CleanupPreview, error) {
	s.inspected = append(s.inspected, workerID)
	return s.previews[workerID], s.previewErrors[workerID]
}

func (s *sectionCloseService) CloseWorkerResult(_ context.Context, workerID string) (core.CloseResult, error) {
	s.closed = append(s.closed, workerID)
	return s.closeResults[workerID], s.closeErrors[workerID]
}

// CloseIdleWorker refuses a worker listed in busy, as the service does for one
// that got work after the snapshot.
func (s *sectionCloseService) CloseIdleWorkerResult(ctx context.Context, workerID string) (core.CloseResult, error) {
	if s.busy[workerID] {
		return core.CloseResult{}, fmt.Errorf("%w: worker has a queued request", core.ErrWorkerCloseRefused)
	}
	return s.CloseWorkerResult(ctx, workerID)
}

func (s *sectionCloseService) snapshot(data core.Snapshot) snapshotMessage {
	data.Workers = slices.DeleteFunc(slices.Clone(data.Workers), func(worker core.Worker) bool {
		return slices.Contains(s.closed, worker.ID) && s.closeErrors[worker.ID] == nil
	})
	return snapshotMessage{sessionID: "a", data: data}
}

func closeTestWorker(id, name, status string) core.Worker {
	return core.Worker{
		ID: id, Status: status,
		WorkerIdentity: core.WorkerIdentity{Name: name, RunLabel: "Night run"},
		WorkerOwner:    core.WorkerOwner{OwnerID: "release", OwnerLabel: "Release conversation"},
	}
}

func sectionCloseModel(width, height int, mode local.WorkerGrouping) model {
	m := testModel(width, height)
	m.sessions[0].info.Shared = true
	m.settings = &local.TUISettings{WorkerGrouping: mode}
	m.data = core.Snapshot{Workers: []core.Worker{
		closeTestWorker("alpha", "Alpha", "ready"),
		closeTestWorker("beta", "Beta", "ready"),
	}}
	return m
}

func openSectionClose(m model, service *sectionCloseService) (model, tea.Cmd) {
	m = shortcut(m, tea.KeyCtrlG)
	cmd := m.confirmClose(service)
	return m, cmd
}

// deliverSectionCloseCommands runs the commands and delivers their messages without a socket.
func deliverSectionCloseCommands(m model, cmd tea.Cmd) model {
	if cmd == nil {
		return m
	}

	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, command := range batch {
			m = deliverSectionCloseCommands(m, command)
		}
		return m
	}

	next, _ := m.Update(msg)
	return next.(model)
}

func TestF1ConfirmsTheSelectedSectionInEveryGroupingView(t *testing.T) {
	for _, test := range []struct {
		mode  local.WorkerGrouping
		label string
	}{
		{local.GroupByConversation, "Release conversation"},
		{local.GroupByRun, "Night run"},
		{local.GroupByState, "Ready, read"},
	} {
		t.Run(string(test.mode), func(t *testing.T) {
			m := sectionCloseModel(150, 24, test.mode)
			outside := closeTestWorker("outside", "Other worker", "working")
			outside.OwnerID, outside.RunLabel = "other", "Other run"
			m.data.Workers = append(m.data.Workers, outside)

			m = shortcut(m, tea.KeyCtrlG)
			find(t, m, "▌▸ "+test.label)
			m = shortcut(m, tea.KeyF1)

			find(t, m, "Close 2 workers in "+test.label+"?")
			find(t, m, "○ Alpha · ready, read")
			find(t, m, "○ Beta · ready, read")
			find(t, m, "Enter close section")
		})
	}
}

func TestF1OnAWorkerStillConfirmsOnlyThatWorker(t *testing.T) {
	m := sectionCloseModel(80, 24, local.GroupByRun)
	m = shortcut(m, tea.KeyF1)
	find(t, m, "Close Alpha?")
	find(t, m, "Enter close worker")

	service := &sectionCloseService{}
	m.closeConfirmation.client = service
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = deliverSectionCloseCommands(next.(model), cmd)

	if !slices.Equal(service.closed, []string{"alpha"}) {
		t.Fatalf("close requests = %v, want [alpha]", service.closed)
	}
	find(t, m, "Worker closed · History saved")
}

func TestClosingALegacyRunDoesNotCloseTheOtherOwnersWorkers(t *testing.T) {
	m := sectionCloseModel(100, 24, local.GroupByRun)
	m.data.Workers[1].OwnerID, m.data.Workers[1].OwnerLabel = "other", "Other conversation"
	m.data.Workers[1].Status = "working"
	service := &sectionCloseService{}
	m, _ = openSectionClose(m, service)
	find(t, m, "Close 1 worker in Night run · Release conversation?")
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	deliverSectionCloseCommands(next.(model), cmd)
	if !slices.Equal(service.closed, []string{"alpha"}) {
		t.Fatalf("close requests = %v, want [alpha]", service.closed)
	}
}

func TestSectionCloseListsWorkersAndWarnsAboutEachRisk(t *testing.T) {
	m := sectionCloseModel(80, 28, local.GroupByRun)
	m.data.Workers = []core.Worker{
		closeTestWorker("working", "Working worker", "working"),
		closeTestWorker("queued", "Queued worker", "queued"),
		closeTestWorker("approval", "Approval worker", "awaiting approval"),
		closeTestWorker("question", "Question worker", "awaiting answer"),
		closeTestWorker("writer", "Writing worker", "ready"),
		closeTestWorker("finished", "Finished worker", "ready"),
	}
	m.data.Workers[4].Role = writingRole
	m.data.Workers[4].Worktree = &core.Worktree{Branch: "worker/writer"}
	service := &sectionCloseService{previews: map[string]core.CleanupPreview{
		"writer": {Head: "head", Base: "base", Branch: "worker/writer", Changes: []string{"?? notes.md"}, Unmerged: []string{"head A commit"}},
	}}

	m, preview := openSectionClose(m, service)
	find(t, m, "Close 6 workers in Night run?")
	find(t, m, "! Checking worktree…")
	if preview == nil || len(service.inspected) != 0 {
		t.Fatalf("expected a pending inspection, got requests %v", service.inspected)
	}
	if _, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil {
		t.Fatal("Enter requested a close before the worktree warnings loaded")
	}

	m = deliverSectionCloseCommands(m, preview)
	if !slices.Equal(service.inspected, []string{"writer"}) {
		t.Fatalf("preview requests = %v, want [writer]", service.inspected)
	}
	for _, test := range []struct {
		row      string
		warnings []string
	}{
		{"● Working worker · working", []string{"Cancels active and queued requests"}},
		{"● Queued worker · queued", []string{"Cancels active and queued requests"}},
		{"◉ Approval worker · awaiting approval", []string{"Pending approval"}},
		{"◉ Question worker · awaiting answer", []string{"Pending question"}},
		{"○ Writing worker · ready, read", []string{"Uncommitted files", "Unmerged commits on worker/writer"}},
		{"○ Finished worker · ready, read", nil},
	} {
		t.Run(test.row, func(t *testing.T) {
			_, row := find(t, m, test.row)
			lines := screen(m)
			for i, warning := range test.warnings {
				if got := lines[row+i+1]; !strings.Contains(got, "! "+warning) {
					t.Errorf("row below %q = %q, want %q", test.row, got, warning)
				}
			}
			if got := lines[row+len(test.warnings)+1]; strings.Contains(got, "  ! ") {
				t.Errorf("unexpected warning below %q: %q", test.row, got)
			}
		})
	}
	find(t, m, "Enter close section")
}

func TestSectionCloseShowsWhenAWorktreePreviewIsUnavailable(t *testing.T) {
	m := sectionCloseModel(80, 24, local.GroupByRun)
	m.data.Workers[0].Role = writingRole
	m.data.Workers[0].Worktree = &core.Worktree{}
	service := &sectionCloseService{previewErrors: map[string]error{"alpha": errors.New("unavailable")}}

	m, preview := openSectionClose(m, service)
	m = deliverSectionCloseCommands(m, preview)

	_, row := find(t, m, "○ Alpha · ready, read")
	if got := screen(m)[row+1]; !strings.Contains(got, "! Worktree preview unavailable") {
		t.Fatalf("warning = %q", got)
	}
	find(t, m, "Enter close section")
}

func TestSectionCloseClosesOnlyTheWorkersListedWhenConfirmed(t *testing.T) {
	m := sectionCloseModel(80, 24, local.GroupByRun)
	service := &sectionCloseService{}
	m, _ = openSectionClose(m, service)

	data := m.data
	data.Workers = append(slices.Clone(data.Workers), closeTestWorker("new", "New worker", "ready"))
	next, _ := m.Update(service.snapshot(data))
	m = next.(model)
	find(t, m, "Close 2 workers in Night run?")
	if strings.Contains(m.View(), "New worker") {
		t.Fatal("the dialog included a worker that joined after it opened")
	}

	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = deliverSectionCloseCommands(next.(model), cmd)
	if !slices.Equal(service.closed, []string{"alpha", "beta"}) {
		t.Fatalf("close requests = %v, want [alpha beta]", service.closed)
	}

	next, _ = m.Update(service.snapshot(data))
	m = shortcut(next.(model), tea.KeyCtrlG)
	find(t, m, "○ New worker ready, read")
	if strings.Contains(m.View(), "Alpha") || strings.Contains(m.View(), "Beta") {
		t.Fatal("a closed worker is still listed")
	}
}

func TestSectionCloseUpdatesTheListWhenAWorkerLeaves(t *testing.T) {
	m := sectionCloseModel(80, 24, local.GroupByState)
	service := &sectionCloseService{}
	m, _ = openSectionClose(m, service)

	data := m.data
	data.Workers = slices.Clone(data.Workers)
	data.Workers[0].Status = "working"
	next, _ := m.Update(service.snapshot(data))
	m = next.(model)
	find(t, m, "Close 1 worker in Ready, read?")
	find(t, m, "○ Beta · ready, read")
	if strings.Contains(m.View(), "Alpha") {
		t.Fatal("the dialog still lists a worker which moved to Working")
	}

	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	deliverSectionCloseCommands(next.(model), cmd)
	if !slices.Equal(service.closed, []string{"beta"}) {
		t.Fatalf("close requests = %v, want [beta]", service.closed)
	}
}

func TestSectionCloseDismissesWithoutClosingAnyWorker(t *testing.T) {
	for _, test := range []struct {
		name string
		msg  func(model) tea.Msg
	}{
		{"Escape", func(model) tea.Msg { return tea.KeyMsg{Type: tea.KeyEsc} }},
		{"outside click", func(model) tea.Msg {
			return tea.MouseMsg{X: 1, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress}
		}},
		{"empty section in snapshot", func(m model) tea.Msg {
			data := m.data
			data.Workers = slices.Clone(data.Workers)
			for i := range data.Workers {
				data.Workers[i].RunLabel = "A different run"
			}
			return snapshotMessage{sessionID: m.current, data: data}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := sectionCloseModel(80, 24, local.GroupByRun)
			service := &sectionCloseService{}
			m, _ = openSectionClose(m, service)

			next, _ := m.Update(test.msg(m))
			m = next.(model)
			if strings.Contains(m.View(), "Confirm close") || len(service.closed) != 0 {
				t.Fatalf("dismissal left a confirmation or sent close requests: %v", service.closed)
			}
			if m.closeConfirmation != nil {
				t.Fatal("dismissal left the close dialog ready to confirm")
			}
			if m.workerGrouping() != local.GroupByRun {
				t.Fatal("dismissal changed the worker grouping")
			}
			find(t, m, "Tab better-")
			if _, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil {
				t.Fatal("Enter still issued a request after dismissal")
			}
		})
	}
}

func TestSectionCloseReportsFailuresAndKeepsThoseWorkersListed(t *testing.T) {
	m := sectionCloseModel(80, 24, local.GroupByRun)
	m.data.Workers = append(m.data.Workers, closeTestWorker("gamma", "Gamma", "ready"))
	service := &sectionCloseService{closeErrors: map[string]error{
		"alpha": errors.New("could not save Alpha"),
		"gamma": errors.New("could not save Gamma"),
	}}
	m, _ = openSectionClose(m, service)

	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = deliverSectionCloseCommands(next.(model), cmd)
	if !slices.Equal(service.closed, []string{"alpha", "beta", "gamma"}) {
		t.Fatalf("close requests = %v, want [alpha beta gamma]", service.closed)
	}

	next, _ = m.Update(service.snapshot(m.data))
	m = next.(model)
	find(t, m, "2 of 3 failed · could not save Alpha")
	m = shortcut(m, tea.KeyCtrlG)
	find(t, m, "○ Alpha ready, read")
	find(t, m, "○ Gamma ready, read")
	if strings.Contains(m.View(), "Beta") {
		t.Fatal("the worker that closed is still listed")
	}
}

func TestSectionCloseIgnoresTypingAndPastedConfirmation(t *testing.T) {
	m := sectionCloseModel(80, 24, local.GroupByRun)
	service := &sectionCloseService{}
	m, _ = openSectionClose(m, service)
	before := m.View()

	keys := []tea.KeyMsg{
		letter("enter"), letter("esc"), letter("down"),
		{Type: tea.KeyBackspace}, {Type: tea.KeySpace},
		{Type: tea.KeyEnter, Paste: true},
		{Type: tea.KeyEnter, Alt: true},
	}
	for _, character := range "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789?!" {
		keys = append(keys, letter(string(character)))
	}
	for _, key := range keys {
		next, cmd := m.Update(key)
		if cmd != nil || next.(model).View() != before || len(service.closed) != 0 {
			t.Fatalf("typing %q changed the dialog or requested a close", key.String())
		}
	}
}

func TestSectionCloseFitsAndSanitizesUntrustedTextAtSupportedWidths(t *testing.T) {
	for _, width := range []int{50, 80, 150} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			const untrusted = "\x1b[2J\u202e"
			longName := strings.Repeat("長", 120)
			m := sectionCloseModel(width, 24, local.GroupByRun)
			worker := &m.data.Workers[0]
			worker.Name = "Alpha\n" + untrusted + "team " + longName
			worker.RunLabel = "Night\n" + untrusted + "run " + longName
			worker.Role, worker.Worktree = writingRole, &core.Worktree{Branch: "feature"}
			m.data.Workers[1].RunLabel = worker.RunLabel
			service := &sectionCloseService{previews: map[string]core.CleanupPreview{
				"alpha": {Head: "head", Base: "base", Branch: "feature\n" + untrusted + "audit " + longName, Unmerged: []string{"head Change"}},
			}}

			m, preview := openSectionClose(m, service)
			m = deliverSectionCloseCommands(m, preview)

			find(t, m, "Close 2 workers in Night run")
			_, row := find(t, m, "○ Alpha team ")
			if !strings.Contains(screen(m)[row], " · ready, read") {
				t.Fatal("the name pushed the state off its row")
			}
			find(t, m, "! Unmerged commits on feature audit")
			view := m.View()
			if strings.Contains(view, "\x1b[2J") || strings.ContainsRune(view, '\u202e') {
				t.Fatal("untrusted terminal controls reached the view")
			}
			lines := strings.Split(view, "\n")
			if len(lines) != m.height {
				t.Fatalf("view has %d lines, want %d", len(lines), m.height)
			}
			for i, line := range lines {
				if cells := lipgloss.Width(line); cells > width {
					t.Errorf("line %d is %d cells wide, want at most %d", i, cells, width)
				}
			}
		})
	}
}

func TestSectionCloseScrollsAndShowsHowManyLinesRemain(t *testing.T) {
	m := sectionCloseModel(50, 10, local.GroupByRun)
	m.data.Workers = nil
	for i := 1; i <= 10; i++ {
		name := fmt.Sprintf("Worker %02d", i)
		m.data.Workers = append(m.data.Workers, closeTestWorker(name, name, "ready"))
	}
	m = shortcut(m, tea.KeyCtrlG)
	m = shortcut(m, tea.KeyF1)

	find(t, m, "Close 10 workers in Night run?")
	find(t, m, "Worker 01 · ready, read")
	find(t, m, "6 lines below")
	m = shortcut(m, tea.KeyDown)
	find(t, m, "5 lines below")
	next, _ := m.Update(tea.MouseMsg{X: 2, Y: 4, Button: tea.MouseButtonWheelDown})
	m = next.(model)
	find(t, m, "2 lines below")
	m = shortcut(m, tea.KeyPgDown)
	find(t, m, "Worker 10 · ready, read")
	find(t, m, "6 lines above")
	find(t, m, "Close 10 workers in Night run?")
	m = shortcut(m, tea.KeyPgUp)
	find(t, m, "4 lines below")
}

func TestSectionCloseIsListedInTheFooterKeyHelpAndReference(t *testing.T) {
	for _, width := range []int{50, 80, 150} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			m := sectionCloseModel(width, 24, local.GroupByRun)
			m = shortcut(m, tea.KeyCtrlG)
			x, y := footerButtonPosition(t, m, "close-worker")
			find(t, click(m, x, y), "Close 2 workers in Night run?")

			next, _ := m.Update(letter("?"))
			help, x, y := scrollHelpTo(t, next.(model), "Close the worker or section")
			find(t, click(help, x, y), "Close 2 workers in Night run?")
		})
	}

	reference, err := os.ReadFile("../../docs/reference.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"selected header in the conversation, run or state view", "F1 close section", "Enter close section"} {
		if !strings.Contains(string(reference), text) {
			t.Errorf("the reference lacks %q", text)
		}
	}
}

func TestAClickNeverConfirmsTheSectionClose(t *testing.T) {
	for _, width := range []int{50, 80, 150} {
		m := shortcut(sectionCloseModel(width, 24, local.GroupByRun), tea.KeyCtrlG)

		// The dialog's confirm label takes the place of the button that opened
		// it, so a double click lands on it.
		x, y := footerButtonPosition(t, m, "close-worker")
		m = click(m, x, y)
		find(t, m, "Close 2 workers in Night run?")
		m = click(m, x, y)
		x, y = find(t, m, "Enter close section")
		m = click(m, x, y)
		if m.closeConfirmation == nil || len(m.closingWorkers) != 0 {
			t.Fatalf("%d columns: a click confirmed or dismissed the dialog (closing %v)", width, m.closingWorkers)
		}

		x, y = find(t, m, "Esc back")
		m = click(m, x, y)
		if m.closeConfirmation != nil || len(m.closingWorkers) != 0 {
			t.Fatalf("%d columns: a click on Esc back left the dialog open or closed workers (%v)", width, m.closingWorkers)
		}
	}
}

func TestSectionCloseWarnsFromTheRequestsOfAWorker(t *testing.T) {
	m := sectionCloseModel(80, 28, local.GroupByRun)
	m.data.Requests = map[string]core.Request{}
	m.data.Workers = nil
	add := func(id string, requests ...core.Request) {
		worker := closeTestWorker(id, id, "ready")
		for index, request := range requests {
			request.Receipt = core.Receipt{WorkerID: id, RequestID: fmt.Sprintf("%s-%d", id, index)}
			m.data.Requests[request.RequestID] = request
			worker.RequestIDs = append(worker.RequestIDs, request.RequestID)
			worker.LatestRequestID = request.RequestID
		}
		m.data.Workers = append(m.data.Workers, worker)
	}
	add("asks", core.Request{Status: "completed", ResultRead: true, Approvals: []core.Approval{{ID: "approval", State: "pending"}}})
	add("wonders", core.Request{Status: "completed", ResultRead: true, Questions: []core.Question{{ID: "question", State: "pending"}}})
	add("waits", core.Request{Status: "completed", ResultRead: true}, core.Request{Status: "queued"})
	add("done", core.Request{Status: "completed", ResultRead: true})

	m, _ = openSectionClose(m, &sectionCloseService{})
	lines := screen(m)
	warningAfter := func(name string) string {
		for index, line := range lines {
			if strings.Contains(line, " "+name+" · ") && index+1 < len(lines) {
				return strings.TrimSpace(strings.Trim(lines[index+1], "│"))
			}
		}
		t.Fatalf("the dialog does not list %q:\n%s", name, strings.Join(lines, "\n"))
		return ""
	}
	for name, want := range map[string]string{
		"asks": "! Pending approval", "wonders": "! Pending question", "waits": "! Cancels active and queued requests",
	} {
		if got := warningAfter(name); got != want {
			t.Errorf("warning under %s = %q, want %q", name, got, want)
		}
	}
	if got := warningAfter("done"); strings.HasPrefix(got, "!") {
		t.Errorf("the finished worker carries a warning: %q", got)
	}
}

func TestF1OpensNoSectionDialogWithoutAWorkerToCloseOrOnTheInbox(t *testing.T) {
	service := &sectionCloseService{}

	closing := sectionCloseModel(80, 24, local.GroupByRun)
	closing.closingWorkers = map[string]bool{"alpha": true, "beta": true}
	closing, cmd := openSectionClose(closing, service)
	if closing.closeConfirmation != nil || cmd != nil || strings.Contains(closing.View(), "close section") {
		t.Fatal("a section whose workers are all closing still offers to close it")
	}

	inbox := shortcut(shortcut(sectionCloseModel(80, 24, local.GroupByRun), tea.KeyCtrlG), tea.KeyCtrlL)
	if !inbox.inboxShown() {
		t.Fatal("the Inbox did not open")
	}
	if cmd := inbox.confirmClose(service); inbox.closeConfirmation != nil || cmd != nil {
		t.Fatal("F1 on the Inbox opened a section dialog for a header that is not in sight")
	}
}
