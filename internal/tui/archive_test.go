package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/local/statetest"
)

func TestArchiveShowsWhoClosedWorkerAndOmitsUnknownActor(t *testing.T) {
	for _, actor := range []core.Sender{core.User, core.Coordinator, ""} {
		m := testModel(90, 30)
		worker := core.Worker{ID: "closed", Closed: true, ClosedBy: actor}
		m.archive = &archiveView{reading: true, workers: []local.ArchivedWorker{{
			ArchivedConversation: core.ArchivedConversation{Worker: worker},
		}}}
		body := strings.Join(m.archiveBody(), "\n")
		if actor == "" && strings.Contains(body, "Closed by") || actor != "" && !strings.Contains(body, "Closed by the "+string(actor)) {
			t.Errorf("archive for actor %q: %s", actor, body)
		}
	}
}

func TestArchiveAndWorkerActionsFitInNarrowTerminal(t *testing.T) {
	for _, status := range []string{"working", "awaiting approval"} {
		t.Run(status, func(t *testing.T) {
			m := testModel(50, 22)
			worker := &m.data.Workers[0]
			worker.Status = status
			worker.Worktree = &core.Worktree{Path: "/state/worktrees/w1", Branch: "worker/w1", BaseRef: "refs/heads/main"}
			if status == "awaiting approval" {
				request := m.data.Requests["r2"]
				request.Approvals = []core.Approval{{ID: "approval_1", State: "pending"}}
				m.data.Requests["r2"] = request
			}

			// The footer keeps the keys of the worker's state; the rest are
			// buttons in the key help.
			for _, control := range []struct {
				label string
				acted func(model) bool
			}{
				{"Ctrl+K stop", func(m model) bool {
					return asksToCancel(m, "w1")
				}},
				{"F10 changes", func(m model) bool { return m.changes != nil }},
				{"archive", func(m model) bool { return m.archive != nil }},
				{"website", func(m model) bool { return m.current == "b" }},
			} {
				x, y := find(t, m, control.label)
				if !control.acted(click(m, x, y)) {
					t.Errorf("click on %q did not run its action", control.label)
				}
			}

			for _, control := range []struct {
				label string
				acted func(model) bool
			}{
				{"Close the worker", func(m model) bool { return m.closeConfirmation != nil }},
				{"Rename the worker", func(m model) bool { return m.rename != nil }},
				{"Change the model", func(m model) bool { return m.modelPicker != nil }},
				{"Preferences", func(m model) bool { return m.settingsDialog != nil }},
			} {
				x, y := footerButtonPosition(t, m, "help")
				help := click(m, x, y)
				if help.help == nil {
					t.Fatal("click on the help button did not open the key help")
				}

				help, x, y = scrollHelpTo(t, help, control.label)
				if !control.acted(click(help, x, y)) {
					t.Errorf("click on %q in the key help did not run its action", control.label)
				}
			}
		})
	}
}

func TestDelayedWorkerCloseKeepsArchiveNavigationClickable(t *testing.T) {
	for _, result := range []struct {
		name   string
		err    error
		notice string
	}{
		{name: "success", notice: "Worker closed · History saved"},
		{name: "error", err: errors.New("service unavailable"), notice: "Close worker: service unavailable"},
	} {
		t.Run(result.name, func(t *testing.T) {
			m := testModel(50, 22)
			m.closingWorkers = map[string]bool{"w1": true}
			m.archive = &archiveView{workers: []local.ArchivedWorker{{
				SessionLabel: "saved session",
				ArchivedConversation: core.ArchivedConversation{
					Worker: core.Worker{ID: "archived", WorkerIdentity: core.WorkerIdentity{Name: "Earlier worker"},
						Closed: true, RequestIDs: []string{"saved-request"}},
					Requests: map[string]core.Request{"saved-request": {
						Reply: strings.Repeat("Saved reply line\n", 30),
					}},
				},
			}}}

			next, _ := m.Update(workerClosedMessage{sessionID: m.current, workerID: "w1", err: result.err})
			m = next.(model)
			find(t, m, result.notice)

			x, y := find(t, m, "Enter open")
			m = click(m, x, y)
			find(t, m, "Archived conversation · Earlier worker")

			x, y = find(t, m, "Ctrl+U/D scroll")
			m = click(m, x, y)
			if m.archive.offset == 0 {
				t.Fatal("click on scroll did not move through the conversation")
			}

			x, y = find(t, m, "Esc back")
			m = click(m, x, y)
			find(t, m, "Worker archive")
			x, y = find(t, m, "Esc back")
			m = click(m, x, y)
			if m.archive != nil {
				t.Fatal("click on back did not close the archive")
			}
		})
	}
}

func TestArchiveShowsExpandableConversationWithoutLiveSessions(t *testing.T) {
	m := testModel(50, 22)
	worker, request := m.data.Workers[0], m.data.Requests["r1"]
	worker.Closed, worker.Status = true, "closed"
	worker.RequestIDs = []string{request.RequestID}
	m.sessions, m.current, m.data = nil, "", core.Snapshot{}

	x, y := find(t, m, "archive")
	m = click(m, x, y)
	next, _ := m.Update(archiveLoaded{view: m.archive, load: m.archive.load, workers: []local.ArchivedWorker{
		{SessionLabel: "finished session", ArchivedConversation: core.ArchivedConversation{
			Worker: worker, Requests: map[string]core.Request{request.RequestID: request},
		}},
	}})
	m = next.(model)
	find(t, m, "api · finished session")
	m = shortcut(m, tea.KeyEnter)
	find(t, m, "Archived conversation")
	find(t, m, "Done.")

	// The archive folds a finished request like the live conversation.
	find(t, m, "▸ 1 step · tests ✓")
	if strings.Contains(strings.Join(screen(m), "\n"), "exec go test") {
		t.Fatal("archive showed a folded tool group")
	}

	x, y = find(t, m, "▸ 1 step")
	m = click(m, x, y)
	x, y = find(t, m, "▸ exec go test")
	m = click(m, x, y)
	find(t, m, "Call go test ./...")
	if strings.Contains(strings.Join(screen(m), "\n"), "Message this worker") {
		t.Fatal("archive showed a message composer")
	}

	m = shortcut(m, tea.KeyEsc)
	find(t, m, "Worker archive")
	m = shortcut(m, tea.KeyEsc)
	find(t, m, "No running sessions yet")
}

func TestControlYOpensAndClosesTheArchiveAndF11StillWorks(t *testing.T) {
	m := testModel(100, 24)

	open := shortcut(m, tea.KeyCtrlY)
	if open.archive == nil {
		t.Fatal("Ctrl+Y did not open the archive")
	}
	if closed := shortcut(open, tea.KeyCtrlY); closed.archive != nil {
		t.Fatal("Ctrl+Y did not close the archive")
	}

	if shortcut(m, tea.KeyF11).archive == nil {
		t.Fatal("F11 no longer opens the archive")
	}
	if closed := shortcut(shortcut(m, tea.KeyF11), tea.KeyF11); closed.archive != nil {
		t.Fatal("F11 no longer closes the archive")
	}
}

func TestControlYOpensTheArchiveFromTheInboxAndWhileTyping(t *testing.T) {
	m := testModel(100, 24)
	m.drafts["w1"] = draft{text: []rune("half a sentence"), cursor: 15}
	opened := shortcut(m, tea.KeyCtrlY)
	if opened.archive == nil {
		t.Fatal("Ctrl+Y did not open the archive over a message being typed")
	}
	if string(opened.drafts["w1"].text) != "half a sentence" {
		t.Fatalf("Ctrl+Y changed the draft: %q", string(opened.drafts["w1"].text))
	}

	m.inboxOpen = true
	if shortcut(m, tea.KeyCtrlY).archive == nil {
		t.Fatal("Ctrl+Y did not open the archive from the Inbox")
	}
}

func emptyModel(width int, closed int) model {
	m := testModel(width, 24)
	m.keys = keyNotation{mac: false}
	m.sessions, m.data, m.closedWorkers = nil, core.Snapshot{}, closed
	m.sessions = []sessionTab{{info: local.SessionInfo{ID: "a", Label: "api"}}}
	m.current = "a"
	return m
}

func TestEmptyListPointsToTheArchiveWhenWorkersAreClosed(t *testing.T) {
	want := "Nothing needs you. 35 closed workers are in the archive (Ctrl+Y)."

	inbox := emptyModel(120, 35)
	inbox.inboxOpen = true
	find(t, inbox, want)

	list := emptyModel(120, 35)
	var pane []string
	for _, line := range screen(list) {
		if inner, _, found := strings.Cut(strings.TrimPrefix(line, "│"), "│"); strings.HasPrefix(line, "│") && found {
			pane = append(pane, strings.TrimSpace(inner))
		}
	}
	text := strings.Join(pane, " ")
	if !strings.Contains(text, want) {
		t.Errorf("the worker list lacks %q:\n%s", want, strings.Join(screen(list), "\n"))
	}
	if strings.Contains(text, "No workers yet") {
		t.Error("the worker list says no worker yet although closed workers are in the archive")
	}
}

func TestEmptyListNamesTheKeyOfTheSystemAndOneClosedWorker(t *testing.T) {
	m := emptyModel(120, 1)
	m.keys = keyNotation{mac: true}
	m.inboxOpen = true
	find(t, m, "Nothing needs you. 1 closed worker is in the archive (⌃Y).")
}

func TestEmptyListStaysNoWorkersYetWithoutClosedWorkers(t *testing.T) {
	m := emptyModel(120, 0)
	find(t, m, "No workers yet")
	m.inboxOpen = true
	find(t, m, "No workers yet")
	if strings.Contains(strings.Join(screen(m), "\n"), "in the archive") {
		t.Error("the empty state points to an archive without closed workers")
	}
}

func TestClosedWorkerCountDoesNotCrossRepositoryScopes(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", statetest.PrivateDir(t))
	m := emptyModel(105, 1)
	m.scope = &local.RepositoryScope{Name: "alpha", CommonDir: t.TempDir()}
	m.requested, m.allTabs = m.current, m.sessions
	start := time.Now()
	delayed := m.recountClosedWorkers(m.allTabs, start)
	if delayed == nil {
		t.Fatal("missing initial count")
	}
	m = shortcut(m, tea.KeyF12)
	if m.scopeActive() || m.closedWorkers != 0 {
		t.Fatalf("switching to all repositories kept the scoped count %d", m.closedWorkers)
	}
	if m.recountClosedWorkers(m.allTabs, start.Add(time.Second)) == nil {
		t.Fatal("reused the scoped count with the same live workers")
	}
	m.archive = &archiveView{loading: true}
	next, _ := m.Update(archiveLoaded{view: m.archive, workers: []local.ArchivedWorker{{}, {}}})
	late := delayed()
	if late == nil {
		t.Fatal("missing late scoped response")
	}
	next, _ = next.(model).Update(late)
	if got := next.(model).closedWorkers; got != 2 {
		t.Fatalf("late scoped count replaced the archive result with %d", got)
	}
}

func TestClosedWorkerCountFollowsTheArchive(t *testing.T) {
	m := emptyModel(120, 0)
	next, _ := m.Update(closedWorkersCounted{count: 3})
	m = next.(model)
	if m.closedWorkers != 3 {
		t.Fatalf("closed workers = %d, want 3", m.closedWorkers)
	}

	m.archive = &archiveView{loading: true}
	next, _ = m.Update(archiveLoaded{view: m.archive, load: m.archive.load, workers: []local.ArchivedWorker{{}, {}}})
	if got := next.(model).closedWorkers; got != 2 {
		t.Fatalf("closed workers after the archive loaded = %d, want 2", got)
	}
}

func TestClosedWorkersAreCountedWhenTheWorkersChangeOrHalfAMinutePassed(t *testing.T) {
	m := emptyModel(120, 0)
	start := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	tabs := func(ids ...string) []sessionTab {
		var workers []core.Worker
		for _, id := range ids {
			workers = append(workers, core.Worker{ID: id})
		}
		return []sessionTab{{info: local.SessionInfo{ID: "a"}, data: core.Snapshot{Workers: workers}}}
	}

	for _, step := range []struct {
		name    string
		tabs    []sessionTab
		at      time.Duration
		counted bool
	}{
		{"first discovery", tabs("w1", "w2"), 0, true},
		{"same workers a second later", tabs("w1", "w2"), time.Second, false},
		{"same workers in another order", tabs("w2", "w1"), 2 * time.Second, false},
		{"a worker closed", tabs("w1"), 3 * time.Second, true},
		{"same workers 29 seconds later", tabs("w1"), 32 * time.Second, false},
		{"same workers 30 seconds later", tabs("w1"), 33 * time.Second, true},
	} {
		if counted := m.recountClosedWorkers(step.tabs, start.Add(step.at)) != nil; counted != step.counted {
			t.Fatalf("%s: counted = %v, want %v", step.name, counted, step.counted)
		}
	}
}

func TestDiscoveryRemembersItsClosedWorkerCount(t *testing.T) {
	m := emptyModel(120, 0)
	tabs := []sessionTab{{info: local.SessionInfo{ID: "a"}, data: core.Snapshot{Workers: []core.Worker{{ID: "w1"}}}}}

	next, _ := m.Update(discoveryMessage{sessions: tabs})
	if m = next.(model); m.recountClosedWorkers(tabs, time.Now()) != nil {
		t.Fatal("the next discovery second would read the whole archive again")
	}
}

func TestHeaderArchiveButtonShowsTheControlKeyInTheNotationOfTheSystem(t *testing.T) {
	for _, test := range []struct {
		mac  bool
		want string
	}{{true, "⌃Y archive"}, {false, "Ctrl+Y archive"}} {
		m := testModel(120, 24)
		m.keys = keyNotation{mac: test.mac}
		x, y := find(t, m, test.want)
		if click(m, x, y).archive == nil {
			t.Errorf("clicking %q did not open the archive", test.want)
		}
	}
}

func TestWorkerCloseNoticeSaysWhatBecameOfTheWorktree(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result core.CloseResult
		notice string
	}{
		{"removed", core.CloseResult{WorktreeRemoved: true, BranchRemoved: true}, "Worker closed · History saved · Unchanged worktree and branch removed"},
		{"branch kept", core.CloseResult{WorktreeRemoved: true}, "Worker closed · History saved · Worktree removed, branch kept"},
		{"ignored files", core.CloseResult{WorktreeRemoved: true, BranchRemoved: true, IgnoredFilesRemoved: []string{".env", "build/"}},
			"Worker closed · History saved · Worktree and branch removed · 2 ignored entries deleted"},
		{"kept", core.CloseResult{WorktreeKept: "Checkout has uncommitted files"}, "Worker closed · History saved · Worktree kept: Checkout has uncommitted files"},
		{"no worktree", core.CloseResult{}, "Worker closed · History saved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := testModel(140, 22)
			m.closingWorkers = map[string]bool{"w1": true}

			next, _ := m.Update(workerClosedMessage{sessionID: m.current, workerID: "w1", result: tc.result})
			find(t, next.(model), tc.notice)
		})
	}
}

func TestArchivedConversationShowsTheLatestFailureEvenAfterReading(t *testing.T) {
	for _, read := range []bool{false, true} {
		m := failedWorkerModel(90, 30, core.RuntimeCodex)
		worker := m.data.Workers[0]
		worker.Closed, worker.Status, worker.LatestActivity = true, "closed", ""
		latest := m.data.Requests[worker.LatestRequestID]
		latest.ResultRead = read
		m.data.Requests[worker.LatestRequestID] = latest
		m.archive = &archiveView{reading: true, workers: []local.ArchivedWorker{{
			ArchivedConversation: core.ArchivedConversation{Worker: worker, Requests: m.data.Requests},
		}}}
		find(t, m, "✕ failed · closed")
	}
}
