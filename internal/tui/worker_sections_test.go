package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func workerSectionsModel(width, height int) model {
	m := testModel(width, height)
	m.sessions[0].info.Shared = true
	m.data.Workers[0].OwnerID, m.data.Workers[0].OwnerLabel = "first", "First conversation with an exceptionally long directory name"
	m.data.Workers[1].OwnerID, m.data.Workers[1].OwnerLabel = "second", "Second project"
	m.data.Workers[0].RequestIDs = []string{"r1"}
	setStarted := func(id string, minute int64, read bool) {
		request := m.data.Requests[id]
		request.StartedAt = time.Unix(minute*60, 0)
		request.ResultRead = read
		m.data.Requests[id] = request
	}
	setStarted("r1", 2, true)
	setStarted("r3", 5, false)

	add := func(id, owner, status string, minute int64, read bool) {
		requestID := "request-" + id
		m.data.Workers = append(m.data.Workers, core.Worker{ID: id, Status: status,
			WorkerIdentity: core.WorkerIdentity{Name: id}, WorkerOwner: core.WorkerOwner{OwnerID: owner}, RequestIDs: []string{requestID}})
		m.data.Requests[requestID] = core.Request{Receipt: core.Receipt{WorkerID: id, RequestID: requestID},
			Status: "completed", Reply: "A result from " + id}
		setStarted(requestID, minute, read)
	}
	add("unowned", "", "ready", 0, true)
	add("younger-working", "first", "working", 4, true)
	add("older-ready", "first", "ready", 1, true)
	add("unread", "first", "ready", 3, false)
	add("younger-ready", "first", "ready", 7, true)

	return m
}

func TestWorkerSectionsGroupByOwnerAndOrderByStartAndAttention(t *testing.T) {
	m := workerSectionsModel(120, 30)
	sections := m.workerSections()
	want := [][]string{{"unread", "w1", "younger-working", "older-ready", "younger-ready"}, {"w2"}, {"unowned"}}
	if len(sections) != len(want) {
		t.Fatalf("sections = %+v", sections)
	}
	for i, section := range sections {
		var actual []string
		for _, worker := range section.workers {
			actual = append(actual, m.data.Workers[worker.index].ID)
		}
		if !slices.Equal(actual, want[i]) {
			t.Fatalf("section %q worker order = %v, want %v", section.key.value, actual, want[i])
		}
	}
	if sections[0].working != 2 || sections[0].waiting != 1 || sections[2].label != "No conversation" {
		t.Fatalf("section summaries = %+v", sections)
	}

	m.data.Workers[1].OwnerLabel = m.data.Workers[0].OwnerLabel
	if sameLabel := m.workerSections(); len(sameLabel) != len(want) {
		t.Fatalf("equal labels merged distinct owners: %+v", sameLabel)
	}
}

func TestWorkerSectionLabelPrefersTheEarliestNamedWorker(t *testing.T) {
	m := workerSectionsModel(120, 30)
	m.data.Workers[0].OwnerLabel = "first"
	m.data.Workers[3].OwnerLabel = "Younger directory"
	m.data.Workers[4].OwnerLabel = "Older directory"
	older := m.data.Requests["request-older-ready"]
	older.StartedAt = m.data.Requests["request-younger-working"].StartedAt
	m.data.Requests["request-older-ready"] = older

	for range 2 {
		if got := m.workerSections()[0].label; got != "Older directory" {
			t.Fatalf("section label = %q, want the supplied label with the earliest start and worker ID", got)
		}
		slices.Reverse(m.data.Workers)
	}
}

func TestWorkerSectionCountsWorkersWithPendingAttention(t *testing.T) {
	m := workerSectionsModel(120, 30)
	worker := &m.data.Workers[0]
	worker.Status = "awaiting approval"
	request := m.data.Requests["r1"]
	request.Status, request.Error, request.ResultRead = "failed", "Command failed", false
	request.Approvals = []core.Approval{{ID: "approval", State: "pending"}}
	request.Questions = []core.Question{{ID: "question", State: "pending"}}
	m.data.Requests["r1"] = request

	section := m.workerSections()[0]
	counts := section.countLabels(m.theme(), false)
	if section.working != 1 || section.waiting != 2 || !strings.Contains(counts, "◆?✕• 2 need attention") {
		t.Fatalf("section counts = %q, want one working and two needing attention", counts)
	}
	if section.workers[0].index != 0 {
		t.Fatal("worker with pending attention did not move to the front of the section")
	}
}

func TestWorkerSectionKeepsTheSelectedWorkerAsStateAndOwnerChange(t *testing.T) {
	m := workerSectionsModel(120, 30)
	m.selectWorker(5)
	m.rememberReadResult("request-unread")
	if got := m.workerSections()[0].workers[3].index; got != m.selected {
		t.Fatalf("read worker moved to index %d in the snapshot, selected %d", got, m.selected)
	}
	if !m.hasSelectedWorker() || m.data.Workers[m.selected].ID != "unread" {
		t.Fatal("reading the reply changed worker selection")
	}

	m.toggleWorkerSection(m.sectionKey(1))
	data := m.data
	data.Workers = slices.Clone(data.Workers)
	data.Workers[5].OwnerID, data.Workers[5].OwnerLabel = "second", "Second project"
	slices.Reverse(data.Workers)
	m.applySnapshot(data)

	if !m.hasSelectedWorker() || m.data.Workers[m.selected].ID != "unread" || m.foldedSections[m.sectionKey(m.selected)] {
		t.Fatal("the selected worker was lost after moving to a folded section")
	}
	section := m.workerSections()[1]
	if section.key.value != "second" || len(section.workers) != 2 || section.workers[1].index != m.selected {
		t.Fatalf("worker didn't move to its owner's section: %+v", section)
	}
}

func TestWorkerSectionsFitAtSupportedWidths(t *testing.T) {
	for _, width := range []int{120, 80, 50} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			m := workerSectionsModel(width, 70)
			m.sessions[0].subagents = []local.ClaudeSubagent{{ID: "native", Type: "Explorer"}}
			m.keys = notationFor("linux")
			text := strings.Join(screen(m), "\n")
			_, first := find(t, m, "▾ First")
			_, second := find(t, m, "▾ Second")
			_, unowned := find(t, m, "▾ No conversation")
			_, native := find(t, m, "Claude subagents")
			if first >= second || second >= unowned || unowned >= native {
				t.Fatalf("sections misplaced:\n%s", text)
			}
			firstHeader := screen(m)[first]
			for _, label := range []string{"…", "●", "•"} {
				if !strings.Contains(firstHeader, label) {
					t.Fatalf("section header lacks %q: %s", label, firstHeader)
				}
			}
			for row, line := range screen(m) {
				if lipgloss.Width(line) != width {
					t.Fatalf("row %d does not fit %d columns: %q", row, width, line)
				}
			}
			if strings.Contains(text, "╭─ ▌ ● api") {
				t.Fatal("grouped layout drew a worker card")
			}
		})
	}
}

func TestWorkerSectionsScrollToKeepKeyboardSelectionVisible(t *testing.T) {
	m := testModel(50, 20)
	m.sessions[0].info.Shared = true
	m.data = core.Snapshot{}
	m.applySnapshot(workerSectionsModel(50, 20).data)
	find(t, m, "▾ First")
	find(t, m, "▌ ◐ unread")

	glyphs := map[string]string{"api": "●", "younger-working": "●", "older-ready": "○", "younger-ready": "○", "docs": "◐", "unowned": "○"}
	for _, worker := range []string{"api", "younger-working", "older-ready", "younger-ready", "docs", "unowned"} {
		m = shortcut(m, tea.KeyDown)
		find(t, m, "▌ "+glyphs[worker]+" "+worker)
	}
}

func TestCtrlGAndMouseFoldWorkerSections(t *testing.T) {
	for platform, label := range map[string]string{"darwin": "⌃G", "linux": "Ctrl+G"} {
		t.Run(platform, func(t *testing.T) {
			m := workerSectionsModel(50, 58)
			m.keys = notationFor(platform)
			find(t, m, label+" fold")

			m = shortcut(m, tea.KeyCtrlG)
			_, row := find(t, m, "▌▸ First")
			header := screen(m)[row]
			if !(strings.Contains(header, "• 1 reply") || strings.Contains(header, "•1")) || m.hasSelectedWorker() {
				t.Fatal("folded section lost its unread marker or kept a hidden worker selected")
			}
			if strings.Contains(strings.Join(screen(m), "\n"), "younger-working") {
				t.Fatal("folded section still drew worker rows")
			}

			next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlK})
			if cmd != nil || len(next.(model).cancellations) != 0 {
				t.Fatal("cancel targeted a hidden worker")
			}
			m = shortcut(m, tea.KeyDown)
			if !m.hasSelectedWorker() || m.data.Workers[m.selected].ID != "w2" {
				t.Fatal("Down did not skip workers in the folded section")
			}
			m = shortcut(m, tea.KeyUp)
			m = shortcut(m, tea.KeyUp)
			m = shortcut(m, tea.KeyCtrlG)
			if !m.hasSelectedWorker() || m.sectionKey(m.selected).value != "first" {
				t.Fatal("Ctrl+G did not reopen the focused section")
			}

			x, y := find(t, m, "▾ Second")
			m = click(m, x, y)
			find(t, m, "▸ Second")
			x, y = find(t, m, "▸ Second")
			m = click(m, x, y)
			find(t, m, "▾ Second")
		})
	}
}

func TestWorkerSectionSelectionIsSafeWhenFoldedAndEmpty(t *testing.T) {
	m := workerSectionsModel(50, 20)
	m = shortcut(m, tea.KeyCtrlG)
	m.toggleWorkerSection(m.sectionKey(1))
	m.toggleWorkerSection(m.sectionKey(2))
	for range 5 {
		m = shortcut(m, tea.KeyDown)
	}
	if m.hasSelectedWorker() || m.focusedSection == nil || m.focusedSection.value != "" {
		t.Fatal("keyboard navigation selected a hidden worker with all sections folded")
	}

	m = shortcut(m, tea.KeyF3)
	if !m.hasSelectedWorker() || m.focusedResult != "request-unread" {
		t.Fatal("F3 did not reveal the unread worker in a folded section")
	}

	m.applySnapshot(core.Snapshot{})
	for _, key := range []tea.KeyType{tea.KeyUp, tea.KeyDown, tea.KeyCtrlG, tea.KeyEnter, tea.KeyCtrlK} {
		m = shortcut(m, key)
	}
	find(t, m, "No workers yet")
	if m.hasSelectedWorker() || m.focusedSection != nil {
		t.Fatal("empty list kept a stale selection")
	}
}

func TestWorkerSectionFoldsStayWithTheirSession(t *testing.T) {
	m := workerSectionsModel(120, 30)
	m.sessions[0].data = m.data
	m.sessions[1].data = m.data

	m = shortcut(m, tea.KeyCtrlG)
	m = shortcut(m, tea.KeyTab)
	if !m.hasSelectedWorker() || m.current != "b" {
		t.Fatal("switching tabs carried folded state into the other tab")
	}

	m = shortcut(m, tea.KeyTab)
	find(t, m, "▌▸ First")
	m = shortcut(m, tea.KeyCtrlG)
	if !m.hasSelectedWorker() || m.current != "a" {
		t.Fatal("returning to the original tab lost the folded section")
	}
}

func TestWorkerSectionRestoresFocusedHeaderInsteadOfPreviousWorker(t *testing.T) {
	m := workerSectionsModel(120, 30)
	m.sessions[0].data = m.data
	m.sessions[1].data = m.data
	m.selectWorker(6)
	second := m.sectionKey(1)
	m.toggleWorkerSection(second)
	m = shortcut(m, tea.KeyDown)
	if m.focusedSection == nil || *m.focusedSection != second {
		t.Fatal("moving down did not focus the second owner's folded header")
	}

	m = shortcut(m, tea.KeyTab)
	m = shortcut(m, tea.KeyTab)
	find(t, m, "▌▸ Second project")
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlK})
	if cmd != nil || len(next.(model).cancellations) != 0 {
		t.Fatal("Ctrl+K targeted the previously selected worker after returning to a folded header")
	}

	m = shortcut(m, tea.KeyCtrlG)
	if !m.hasSelectedWorker() || m.data.Workers[m.selected].ID != "w2" {
		t.Fatal("unfolding the restored header did not select its worker")
	}
}

func TestF2SwitchesWorkerLayoutAndPersistsSettings(t *testing.T) {
	writeSettingsFixture(t, `{"context_warning_threshold":65,"theme":"paper"}`, 0600)
	m := workerSectionsModel(120, 30)
	m.loadSettings()
	m.changes = &worktreeReview{workerID: "w1"}

	for _, mode := range []local.WorkerGrouping{local.GroupByRun, local.GroupByState, local.GroupFlat} {
		m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyF2})
		if m.workerGrouping() != mode {
			t.Fatalf("F2 selected %q, want %q", m.workerGrouping(), mode)
		}
	}

	if !m.flatWorkerList() || len(m.cancellations) != 0 || m.changes == nil {
		t.Fatal("F2 in the worktree diff did not switch layout without canceling")
	}
	find(t, m, "╭─ ▌ ● api")

	reopened := workerSectionsModel(120, 30)
	reopened.loadSettings()
	if !reopened.flatWorkerList() || reopened.contextWarningThreshold() != 65 || reopened.settings.Theme != local.ThemePaper {
		t.Fatalf("reopened settings = %+v", reopened.settings)
	}
	reopened = applySettingsInput(reopened, tea.KeyMsg{Type: tea.KeyF2})
	find(t, reopened, "▾ First")
	m.loadSettings()
	if m.flatWorkerList() {
		t.Fatal("switching back to grouped failed to persist")
	}
}

func TestF2KeepsApprovalCancellationAvailableWhenReturningToGroupedLayout(t *testing.T) {
	for _, action := range []string{"keyboard", "mouse"} {
		t.Run(action, func(t *testing.T) {
			writeSettingsFixture(t, `{"context_warning_threshold":80}`, 0600)
			m := approvalReviewModel(t, 50, "linux")
			m.sessions[0].info.Shared = true
			m.review = nil
			m.data.Workers[0].OwnerID = "first"
			m.data.Workers[1].OwnerID = "second"
			owner := m.sectionKey(0)
			m.toggleWorkerSection(owner)
			for range 3 {
				m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyF2})
			}
			m = shortcut(m, tea.KeyF4)
			if m.review == nil || !m.foldedSections[owner] {
				t.Fatal("test needs an approval open in the flat layout while its section is folded")
			}

			m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyF2})
			if m.flatWorkerList() || m.review == nil || !m.hasSelectedWorker() ||
				m.data.Workers[m.selected].ID != "w1" || m.foldedSections[owner] {
				t.Fatal("grouped layout hid the worker whose approval was open")
			}

			var input tea.Msg = tea.KeyMsg{Type: tea.KeyCtrlK}
			if action == "mouse" {
				cancel, ok := cancelPlaced(m.footerPlaced())
				if !ok {
					t.Fatal("the grouped approval footer omitted Cancel worker")
				}
				input = tea.MouseMsg{X: cancel.x, Y: m.height - 1, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress}
			}
			next, cmd := m.Update(input)
			if !asksToCancel(next.(model), "w1") || cmd != nil {
				t.Fatal("cancel did not ask about the worker under review")
			}
			next, cmd = next.Update(tea.KeyMsg{Type: tea.KeyEnter})
			if _, pending := next.(model).cancellations["w1"]; !pending || cmd == nil {
				t.Fatal("cancel did not target the worker under review")
			}
		})
	}
}

func TestSingleConversationHasAVisibleFoldableHeader(t *testing.T) {
	m := testModel(120, 30)
	m.sessions[0].info.Shared = true
	for i := range m.data.Workers {
		m.data.Workers[i].OwnerID, m.data.Workers[i].OwnerLabel = "same", "Shared project"
	}

	find(t, m, "Workers · by conversation")
	find(t, m, "▾ Shared project")
	find(t, m, "▌ ● api")

	m = shortcut(m, tea.KeyCtrlG)
	find(t, m, "▌▸ Shared project")
	if m.hasSelectedWorker() {
		t.Fatal("folded conversation retained a hidden worker")
	}
}

func TestSingleWorkerSectionSortsRowsByAttentionWithoutChangingSelection(t *testing.T) {
	m := testModel(120, 30)
	for i := range m.data.Workers {
		m.data.Workers[i].OwnerID, m.data.Workers[i].OwnerLabel = "same", "Shared project"
	}
	m.data.Workers[0].Status = "ready"
	m.data.Workers[1].Status = "awaiting approval"

	older := m.data.Requests["r1"]
	older.StartedAt, older.ResultRead = time.Unix(60, 0), true
	m.data.Requests["r1"] = older
	newer := m.data.Requests["r3"]
	newer.StartedAt, newer.ResultRead = time.Unix(120, 0), true
	newer.Approvals = []core.Approval{{ID: "approval", State: "pending"}}
	m.data.Requests["r3"] = newer

	_, readyRow := find(t, m, "▌ ○ api")
	_, approvalRow := find(t, m, "◉ docs")
	if approvalRow >= readyRow {
		t.Fatal("the pending approval should appear before the read worker")
	}

	newer.Approvals = nil
	m.data.Requests["r3"] = newer
	m.data.Workers[1].Status = "ready"
	_, readyRow = find(t, m, "▌ ○ api")
	_, laterRow := find(t, m, "○ docs")
	if readyRow >= laterRow {
		t.Fatal("ready rows should return to start order and keep the same selected worker")
	}

	m.data.Workers[1].LatestRequestID = "r3"
	m.data.Requests["r3"] = core.Request{Status: "failed", Error: "Unread failure"}
	m.settings = &local.TUISettings{WorkerGrouping: local.GroupFlat}
	_, first := find(t, m, "╭─ ▌ ○ api")
	_, second := find(t, m, "╭─ ✕ docs")
	if first >= second {
		t.Fatal("flat mode should preserve snapshot order")
	}
}
