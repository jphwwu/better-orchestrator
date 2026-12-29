package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func compactKey() tea.KeyMsg {
	return tea.KeyMsg{Type: tea.KeyRunes, Alt: true, Runes: []rune{'v'}}
}

func compactFixture(width, height int) model {
	m := testModel(width, height)
	m.sessions[0].info.Shared = true
	m.data.Workers = nil
	m.data.Requests = make(map[string]core.Request)
	for session := range 3 {
		for agent := range 2 {
			id := fmt.Sprintf("Agent-%d-%d", session, agent)
			m.data.Workers = append(m.data.Workers, core.Worker{
				ID: id, Status: "ready", RequestIDs: []string{id},
				WorkerIdentity: core.WorkerIdentity{Name: id},
				WorkerOwner: core.WorkerOwner{
					OwnerID: fmt.Sprintf("owner-%d", session), OwnerLabel: fmt.Sprintf("Project-%d", session),
				},
			})
			m.data.Requests[id] = core.Request{Task: "Original task for " + id, Status: "completed"}
		}
	}
	return m
}

func TestCompactUsesFullWidthAndShowsSixWorkers(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {120, 32}} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			m, _ := keyOf(compactFixture(size[0], size[1]), compactKey())
			g := m.geometry()
			if g.workers.w != size[0] || g.history != (rect{}) {
				t.Fatalf("compact geometry = %+v", g)
			}
			lines := screen(m)
			if len(lines) != size[1] {
				t.Fatalf("rendered %d lines, want %d", len(lines), size[1])
			}
			for _, line := range lines {
				if lipgloss.Width(line) > size[0] {
					t.Errorf("line exceeds %d cells: %q", size[0], line)
				}
			}
			for section := range 3 {
				find(t, m, fmt.Sprintf("Project-%d", section))
				for worker := range 2 {
					_, y := find(t, m, fmt.Sprintf("Agent-%d-%d", section, worker))
					if !g.workers.contains(2, y) {
						t.Errorf("worker %d/%d is missing from the list", section, worker)
					}
				}
			}
			_, y := find(t, m, "Original task for Agent-0-0")
			if y != g.preview.y+1 || y < g.workers.y+g.workers.h {
				t.Fatalf("task preview row %d overlaps the workers at %+v", y, g.workers)
			}
			find(t, m, "F2 group")
			if strings.Contains(strings.Join(lines, "\n"), "Message this worker") {
				t.Fatal("composer is visible in the compact layout")
			}
		})
	}
}

func TestCompactDistinguishesTheSameWorkerIDAcrossSessions(t *testing.T) {
	tabs := conversationTabs()
	for i := range tabs[:2] {
		tabs[i].data.Workers[0].Name = "Tempo"
	}
	shared := &tabs[0].data
	shared.Workers[0].ListActivity = &core.TUIWorkerActivity{RequestID: "request-1", Task: "Review runtime"}
	request := shared.Requests["request-1"]
	request.Task = "Review runtime in the profile."
	shared.Requests["request-1"] = request

	private := &tabs[1].data
	private.Workers[0].ListActivity = &core.TUIWorkerActivity{RequestID: "request-1"}
	delete(private.Requests, "request-1")

	m := newTerminalModel(t.Context())
	m.width, m.height = 80, 24
	m = deliver(m, discoveryMessage{sessions: tabs})
	m, _ = keyOf(m, compactKey())
	find(t, m, "#2 Tempo · Review runtime")
	find(t, m, "Review runtime in the profile.")
	x, y := find(t, m, "#1 Tempo")
	m = click(m, x, y)
	if m.current != tabs[1].info.ID || selectedID(m) != "worker-1" {
		t.Fatal("click did not select Tempo in the other session")
	}
	find(t, m, "Task unavailable")
	assertAbsent(t, m, "Review runtime in the profile.")
	find(t, m, "#2 Tempo · Review runtime")
	find(t, m, "#1 Tempo")
}

func TestCompactRoundTripKeepsChatStateAndMouseSelectsWorker(t *testing.T) {
	m := compactFixture(120, 32)
	first, second := "Agent-0-0", "Agent-0-1"
	m.drafts[first] = draft{text: []rune("first draft"), cursor: 5}
	m.drafts[second] = draft{text: []rune("second draft"), cursor: 12}
	group := toolGroupKey{workerID: first, requestID: first, turnID: "turn", itemID: "group"}
	m.focusedGroups[first], m.expandedGroups[group] = group, true
	m.focusedResult, m.offset, m.followGroup = first, 3, true
	folded := m.sectionKey(2)
	m.foldedSections = map[workerSectionKey]bool{folded: true}

	x, y := footerButtonPosition(t, m, "toggle-compact")
	m = click(m, x, y)
	find(t, m, "Alt+V chat")
	resized, _ := m.Update(tea.WindowSizeMsg{Width: 60, Height: 14})
	m = resized.(model)
	m, _ = keyOf(m, compactKey())
	if m.compactShown() || selectedID(m) != first || m.focusedResult != first || m.offset != 3 || !m.followGroup ||
		m.focusedGroups[first] != group || !m.expandedGroups[group] || !m.foldedSections[folded] ||
		string(m.drafts[first].text) != "first draft" || m.drafts[first].cursor != 5 {
		t.Fatal("returning to chat changed the selection, draft, history position or folds")
	}
	find(t, m, "first draft")

	m, _ = keyOf(m, compactKey())
	x, y = find(t, m, second)
	m = click(m, x, y)
	if selectedID(m) != second {
		t.Fatalf("mouse selected %q, want %q", selectedID(m), second)
	}
	x, y = footerButtonPosition(t, m, "toggle-compact")
	m = click(m, x, y)
	if m.compactShown() || m.offset != 0 || m.focusedResult != "" {
		t.Fatal("switching workers carried over the old history position")
	}
	find(t, m, "second draft")
	if string(m.drafts[first].text) != "first draft" {
		t.Fatal("switching workers consumed the first draft")
	}
}

func TestCompactKeepsHistoryKeysOutOfTheHiddenConversation(t *testing.T) {
	m := sectionConversation(120, 32)
	m.compact = true
	m.focusedResult = "r1"
	for _, key := range "1234" {
		m, _ = keyOf(m, tea.KeyMsg{Type: tea.KeyRunes, Alt: true, Runes: []rune{key}})
	}
	if len(m.historySections) != 0 || m.focusedResult != "r1" {
		t.Fatal("compact shortcuts changed the hidden conversation")
	}
}

func TestCompactShowsOtherServicesDuringConnectionLoss(t *testing.T) {
	m := newTerminalModel(t.Context())
	m.width, m.height = 80, 24
	m = deliver(m, discoveryMessage{sessions: conversationTabs()})
	m.compact = true
	m.err = fmt.Errorf("offline")
	find(t, m, "Connection lost")
	find(t, m, "Plan2")
	find(t, m, "offline")
	assertAbsent(t, m, "Task preview")
}

func TestCompactPreviewTracksFollowUp(t *testing.T) {
	m, _ := keyOf(testModel(120, 32), compactKey())
	data := m.data
	data.Workers[0].LatestRequestID = "r2"
	first, followUp := data.Requests["r1"], data.Requests["r2"]
	check := func(want string) {
		t.Helper()
		next, _ := m.Update(snapshotMessage{sessionID: m.current, data: data})
		m = next.(model)
		area := m.geometry().preview
		if area.h == 0 {
			t.Fatal("compact task preview is missing")
		}
		line := screen(m)[area.y+1]
		if !strings.Contains(line, want) {
			t.Fatalf("task preview = %q, want %q", line, want)
		}
	}

	first.Status = "working"
	data.Requests["r1"] = first
	check(first.Task)

	first.Status, followUp.Status = "completed", "working"
	data.Requests["r1"], data.Requests["r2"] = first, followUp
	check(followUp.Task)

	data.Workers[0].Status, followUp.Status = "ready", "completed"
	data.Requests["r2"] = followUp
	check(followUp.Task)

	data.Workers[0].LatestRequestID = ""
	check(followUp.Task)

	data.Workers[0].LatestRequestID = "r2"
	delete(data.Requests, "r2")
	check("Task unavailable")

	first.Status, followUp.Status = "queued", "queued"
	data.Requests["r1"], data.Requests["r2"] = first, followUp
	data.Workers[0].Status = "queued"
	check(first.Task)
}

func TestCompactIgnoresTextAndEveryDraftDelivery(t *testing.T) {
	m, _ := keyOf(flatTestModel(60, 14), compactKey())
	m.drafts["w1"] = draft{text: []rune("held draft"), cursor: 4}
	for _, key := range []tea.KeyMsg{
		letter("v"), {Type: tea.KeyRunes, Runes: []rune("pasted"), Paste: true},
		{Type: tea.KeyEnter}, {Type: tea.KeyCtrlS}, {Type: tea.KeyCtrlB},
		{Type: tea.KeyRunes, Alt: true, Runes: []rune{'n'}}, {Type: tea.KeyRunes, Alt: true, Runes: []rune{'i'}},
		{Type: tea.KeyCtrlU}, {Type: tea.KeyBackspace},
	} {
		next, cmd := keyOf(m, key)
		if cmd != nil {
			t.Fatalf("compact key %q returned a command", key.String())
		}
		m = next
	}
	for _, action := range []string{"send", "send-now", "interrupt-send"} {
		next, cmd := m.trigger(action)
		if cmd != nil {
			t.Fatalf("compact action %q returned a command", action)
		}
		m = next.(model)
	}
	// Enter in chat would also schedule the draft to send after cancellation.
	m.cancellations["w1"] = cancellation{}
	m, cmd := keyOf(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil {
		t.Fatal("Enter while canceling in compact returned a command")
	}
	if len(m.drafts) != 1 || string(m.drafts["w1"].text) != "held draft" || m.drafts["w1"].cursor != 4 ||
		m.drafts["w1"].pending || m.drafts["w1"].submission != nil || m.cancellations["w1"].sendAfter {
		t.Fatal("a compact shortcut changed or scheduled a draft")
	}
	for _, b := range m.footerRows()[0] {
		switch b.action {
		case "send", "send-now", "interrupt-send":
			t.Fatalf("compact footer offers %q", b.action)
		}
	}
	m, _ = keyOf(m, letter("?"))
	if m.help == nil {
		t.Fatal("a retained draft prevented compact key help")
	}
	m, x, y := scrollHelpTo(t, m, "locked, open chat with Alt+V")
	m = click(m, x, y)
	if m.help == nil {
		t.Fatal("a locked send entry acted as a button")
	}
}

func TestCompactSurvivesUnchangedLateAndLegacySnapshots(t *testing.T) {
	m, _ := keyOf(testModel(120, 32), compactKey())
	m.drafts["w1"] = draft{text: []rune("w1 draft"), cursor: 8}
	m.drafts["w2"] = draft{text: []rune("w2 draft"), cursor: 8}
	other := testModel(120, 32)
	m.liveView = &local.SnapshotView{Data: m.data}
	find(t, m, loadingConversation)

	for _, message := range []snapshotMessage{
		{sessionID: m.current, unchanged: true},
		{sessionID: "b", data: other.data},
	} {
		next, _ := m.Update(message)
		m = next.(model)
		if selectedID(m) != "w1" || !m.compactShown() {
			t.Fatal("a missing update or an update for a different session changed the compact selection")
		}
		find(t, m, loadingConversation)
	}
	legacy := m.data
	legacy.Workers = legacy.Workers[1:]
	next, _ := m.Update(snapshotMessage{sessionID: m.current, data: legacy})
	m, _ = keyOf(next.(model), compactKey())
	if got := selectedID(m); got != "w2" {
		t.Fatalf("selected worker after close = %q, want w2", got)
	}
	find(t, m, "w2 draft")
	if len(m.drafts) != 2 || string(m.drafts["w1"].text) != "w1 draft" ||
		m.drafts["w1"].pending || m.drafts["w2"].pending {
		t.Fatal("closing the selected worker moved or sent a draft")
	}
}

func TestCompactKeepsGroupingInboxAndScopeIndependent(t *testing.T) {
	m := discoverScoped(t, scopedModel(t))
	m.demo = &demoSession{} // Apply preference edits in memory.
	m = shortcut(m, tea.KeyF12)
	m = selectByID(t, m, "wb")
	m.drafts["wa"] = draft{text: []rune("local draft"), cursor: 11}
	m.drafts["wb"] = draft{text: []rune("other repo draft"), cursor: 16}
	m, _ = keyOf(m, compactKey())

	m = shortcut(m, tea.KeyF2)
	if !m.compactShown() || m.workerGrouping() != local.GroupByRun {
		t.Fatal("F2 left the compact layout or failed to change grouping")
	}
	m = shortcut(m, tea.KeyCtrlL)
	if !m.inboxShown() || m.compactShown() {
		t.Fatal("Ctrl+L did not open the Inbox from compact")
	}
	m = shortcut(m, tea.KeyCtrlF)
	if !m.inboxNeedsReading {
		t.Fatal("the Inbox filter did not work independently")
	}
	m = shortcut(m, tea.KeyCtrlL)
	if !m.compactShown() {
		t.Fatal("leaving the Inbox did not return to compact")
	}
	m = shortcut(m, tea.KeyF12)
	m, _ = keyOf(m, compactKey())
	if m.compactShown() || !m.scopeActive() || selectedID(m) != "wa" || !m.inboxNeedsReading ||
		string(m.drafts["wa"].text) != "local draft" || string(m.drafts["wb"].text) != "other repo draft" {
		t.Fatal("filtering changed the layout, Inbox filter, or draft targets")
	}
}

func TestCompactCancelAndArchiveReturnWithoutSending(t *testing.T) {
	m, _ := keyOf(testModel(60, 14), compactKey())
	m.drafts["w1"] = draft{text: []rune("held draft"), cursor: 10}
	m, cmd := keyOf(m, tea.KeyMsg{Type: tea.KeyCtrlK})
	if cmd != nil || !asksToCancel(m, "w1") {
		t.Fatal("Ctrl+K did not ask before canceling the selected worker")
	}
	m = shortcut(m, tea.KeyEsc)
	if m.closeConfirmation != nil || !m.compactShown() || len(m.cancellations) != 0 {
		t.Fatal("Esc failed to return from the cancel confirmation")
	}
	m, cmd = keyOf(m, tea.KeyMsg{Type: tea.KeyCtrlY})
	if m.archive == nil || cmd == nil {
		t.Fatal("the archive did not open")
	}
	// Deliver an empty archive result without reading the user's state.
	next, _ := m.Update(archiveLoaded{view: m.archive, load: m.archive.load})
	m = next.(model)
	m = shortcut(m, tea.KeyEsc)
	if m.archive != nil || !m.compactShown() {
		t.Fatal("Esc did not return from the archive to compact")
	}
	m, _ = keyOf(m, compactKey())
	find(t, m, "held draft")
	if m.drafts["w1"].pending || m.drafts["w1"].submission != nil {
		t.Fatal("returning from cancel or the archive sent the draft")
	}
}
