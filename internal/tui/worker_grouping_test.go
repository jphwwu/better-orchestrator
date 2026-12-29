package tui

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/muesli/termenv"
)

func TestRapidF2PressesCycleFromTheLastQueuedMode(t *testing.T) {
	writeSettingsFixture(t, "{}", 0600)
	m := testModel(80, 24)
	m.loadSettings()
	next, save := m.Update(tea.KeyMsg{Type: tea.KeyF2})
	if save == nil {
		t.Fatal("first F2 press did not schedule a save")
	}

	next, concurrent := next.Update(tea.KeyMsg{Type: tea.KeyF2})
	if concurrent != nil {
		t.Fatal("second F2 press started a concurrent save")
	}

	next, save = next.Update(save())
	if next.(model).workerGrouping() != local.GroupByRun || save == nil {
		t.Fatal("second change did not wait for run grouping")
	}
	next, _ = next.Update(save())
	m = next.(model)
	m.loadSettings()
	if m.workerGrouping() != local.GroupByState {
		t.Fatalf("reopened mode = %s", m.workerGrouping())
	}
}

func TestGroupCountsOnlyIncludeWorkersInTheRepositoryScope(t *testing.T) {
	m := scopedModel(t)
	for i := range m.allTabs[0].data.Workers {
		m.allTabs[0].data.Workers[i].RunLabel = "Night"
	}

	m = discoverScoped(t, m)
	m.applySettings(local.TUISettings{WorkerGrouping: local.GroupByRun}, nil)
	sections := m.workerSections()
	if len(sections) != 1 || sections[0].ready != 2 || sections[0].working != 0 {
		t.Fatalf("scoped run counts = %+v", sections)
	}

	m = shortcut(m, tea.KeyF12)
	sections = m.workerSections()
	if len(sections) != 1 || sections[0].ready != 2 || sections[0].working != 1 {
		t.Fatalf("unscoped run counts = %+v", sections)
	}
}

func TestLegacyRunGroupingUsesExactLabelsWithinAConversation(t *testing.T) {
	m := workerSectionsModel(120, 60)
	m.settings = &local.TUISettings{WorkerGrouping: local.GroupByRun}
	m.data.Workers[1].WorkerOwner = m.data.Workers[0].WorkerOwner
	m.data.Workers[0].Name, m.data.Workers[0].RunLabel = "Night 06 Profile", "Night"
	m.data.Workers[1].Name, m.data.Workers[1].RunLabel = "Nightly check", "Night"
	m.data.Workers[3].Name, m.data.Workers[3].RunLabel = "night", "night"
	m.data.Workers[4].RunLabel = "No run label"

	sections := m.workerSections()
	if len(sections) != 4 || sections[len(sections)-1].key.value != "" {
		t.Fatalf("run sections = %+v", sections)
	}

	for _, section := range sections {
		if section.key.value == "Night" && (len(section.workers) != 2 || section.workers[0].index != 1) {
			t.Fatalf("Night should contain the unread worker first: %+v", section.workers)
		}
	}

	find(t, m, "Tab better-orchestrator · run")
	find(t, m, "● 06 Profile working")
	find(t, m, "◐ Nightly check ready, unread")
	find(t, m, "● night working")
	m = shortcut(m, tea.KeyF7)
	find(t, m, "Night 06 Profile")
}

func TestStateGroupingMovesTheSelectedWorkerIntoFoldedReadySectionWhenRead(t *testing.T) {
	m := workerSectionsModel(120, 70)
	m.settings = &local.TUISettings{WorkerGrouping: local.GroupByState}
	m.data.Workers[5].OwnerLabel = "Night run"
	m.selectWorker(5)
	m.toggleWorkerSection(m.sectionKey(2))

	sections := m.workerSections()
	var counts []int
	for _, section := range sections {
		counts = append(counts, len(section.workers))
	}
	if !slices.Equal(counts, []int{2, 2, 3}) {
		t.Fatalf("counts in attention, working, ready order = %v", counts)
	}
	find(t, m, "Tab better-orchestrator · state")
	find(t, m, "Night run")
	find(t, m, "▸ Ready, read")

	m.openResult("request-unread")
	if m.focusedResult != "request-unread" || !m.hasSelectedWorker() || m.data.Workers[m.selected].ID != "unread" {
		t.Fatal("reading the worker's result lost the selection")
	}
	find(t, m, "▾ Ready, read")
	if key := m.sectionKey(m.selected); key.value != "Ready, read" || m.foldedSections[key] {
		t.Fatalf("selected worker hidden after reading its reply: %+v", key)
	}
}

func TestFoldedStateHeaderKeepsFocusWhenItsLastWorkerMoves(t *testing.T) {
	m := testModel(120, 30)
	m.applySettings(local.TUISettings{WorkerGrouping: local.GroupByState}, nil)
	m = shortcut(m, tea.KeyCtrlG)

	for _, worker := range m.data.Workers {
		for _, requestID := range worker.RequestIDs {
			request := m.data.Requests[requestID]
			request.ResultRead = true
			m.data.Requests[requestID] = request
		}
	}
	m.applySnapshot(m.data)
	find(t, m, "▌▸ Unread results")
	next, cancel := m.Update(tea.KeyMsg{Type: tea.KeyCtrlK})
	if cancel != nil || next.(model).hasSelectedWorker() {
		t.Fatal("an emptied section allowed canceling an unrelated worker")
	}

	m = shortcut(m, tea.KeyCtrlG)
	find(t, m, "▾ Unread results")
}

func TestRunAndConversationWithIdenticalKeysFoldIndependently(t *testing.T) {
	m := workerSectionsModel(120, 50)
	// A legacy run is scoped to the conversation as well as the label.
	m.data.Workers[1].WorkerOwner = m.data.Workers[0].WorkerOwner
	m.data.Workers[1].RunLabel = m.data.Workers[1].OwnerID
	conversation := m.sectionKey(1)
	m.toggleWorkerSection(conversation)
	m.applySettings(local.TUISettings{WorkerGrouping: local.GroupByRun}, nil)
	run := m.sectionKey(1)
	if m.foldedSections[run] {
		t.Fatal("the folded conversation hid a run with the same label")
	}

	x, y := find(t, m, "▾ first")
	m = click(m, x, y)
	if !m.foldedSections[run] || !m.foldedSections[conversation] {
		t.Fatal("click did not fold the run independently")
	}

	data := m.data
	data.Workers = slices.Clone(data.Workers)
	data.Workers[0].RunLabel = "first"
	slices.Reverse(data.Workers)
	m.applySnapshot(data)
	if !m.hasSelectedWorker() || m.data.Workers[m.selected].ID != "w1" || m.foldedSections[run] || !m.foldedSections[conversation] {
		t.Fatal("moving the selected worker to a folded run opened the wrong sections")
	}
}

func TestMovingSelectedWorkerKeepsAnotherOwnersRunFolded(t *testing.T) {
	m := workerSectionsModel(120, 50)
	m.data.Workers[1].RunLabel = "second"
	m.applySettings(local.TUISettings{WorkerGrouping: local.GroupByRun}, nil)
	other := m.sectionKey(1)
	m.toggleWorkerSection(other)
	data := m.data
	data.Workers = slices.Clone(data.Workers)
	data.Workers[0].RunLabel = "second"
	slices.Reverse(data.Workers)
	m.applySnapshot(data)
	if !m.hasSelectedWorker() || m.data.Workers[m.selected].ID != "w1" ||
		!m.foldedSections[other] || m.foldedSections[m.sectionKey(m.selected)] {
		t.Fatal("moving a worker opened another owner's run or lost the selected worker")
	}
}

func TestGroupedRowsUseThemeColorsAndFillBothSelectedLines(t *testing.T) {
	profile := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(profile) })

	m := testModel(120, 24)
	m.settings = &local.TUISettings{WorkerGrouping: local.GroupByRun, Theme: local.ThemeMidnight}
	worker := m.data.Workers[0]
	worker.Kind, worker.RunLabel, worker.Name = "implementer", "Night", "Night Profile"
	worker.Usage = exampleWorkerUsage()
	rows := m.groupedWorkerEntry(worker, m.cardInfo(worker), 60, true, " •")
	for _, row := range rows {
		if lipgloss.Width(row) != 60 || !strings.Contains(row, "48;2;21;40;58") {
			t.Fatalf("selected row lacks the theme background across its width: %q", row)
		}
	}
	if !strings.HasPrefix(ansi.Strip(rows[0]), "▌ ● Profile working •") || !strings.Contains(rows[0], "38;2;120;221;234") {
		t.Fatalf("selected title = %q", rows[0])
	}
	if !strings.Contains(ansi.Strip(rows[1]), "implementer · astra 6.2 · 84% · Running go test") {
		t.Fatalf("detail = %q", ansi.Strip(rows[1]))
	}

	heading := m.sectionHeading(m.workerSections()[0], 60)
	if lipgloss.Width(heading) != 60 || !strings.HasSuffix(ansi.Strip(heading), "2 replies") || !strings.Contains(heading, "48;2;28;43;65") {
		t.Fatalf("header lacks a full-width group bar with right-aligned counts: %q", heading)
	}
}

func TestGroupedRowsShowProgressCheckAndKeepDecisionLabels(t *testing.T) {
	for _, grouping := range []local.WorkerGrouping{local.GroupByConversation, local.GroupByRun, local.GroupByState} {
		for _, terminalWidth := range []int{48, 120, 192} {
			m := cardModel(terminalWidth, 30, grouping)
			width := m.geometry().workers.w - 2
			writer := m.data.Workers[0]
			writer.Name = "A long worker name that needs the available space"
			writer.Kind = "implementer"
			writer.Usage = exampleWorkerUsage()
			writer.ProgressCheck = &core.ProgressCheck{Episode: 1}
			rows := m.groupedWorkerEntry(writer, m.cardInfo(writer), width, false, "")
			detail := ansi.Strip(rows[1])
			if !strings.Contains(detail, "Check progress · Running go test") || lipgloss.Width(detail) != width {
				t.Errorf("%s at %d columns: progress row = %q", grouping, terminalWidth, detail)
			}
			if terminalWidth == 192 && (!strings.Contains(detail, "⎇") || !strings.Contains(detail, "+2 ~1")) {
				t.Errorf("%s at %d columns: branch changes missing from %q", grouping, terminalWidth, detail)
			}

			decision := m.data.Workers[1]
			decision.Name = writer.Name
			for _, status := range []string{"awaiting approval", "awaiting answer"} {
				decision.Status = status
				title := ansi.Strip(m.groupedWorkerEntry(decision, m.cardInfo(decision), width, true, " ?")[0])
				if !strings.Contains(title, status) || lipgloss.Width(title) != width {
					t.Errorf("%s at %d columns: decision row = %q, want %q", grouping, terminalWidth, title, status)
				}
			}
		}
	}
}

func TestNativeSubagentStaysSelectedAcrossGroupingModes(t *testing.T) {
	m := testModel(80, 24)
	m.sessions[0].subagents = []local.ClaudeSubagent{{ID: "native", Type: "Explorer"}}
	m.selectClaudeSubagent("native")
	for _, mode := range []local.WorkerGrouping{local.GroupByRun, local.GroupByState, local.GroupFlat, local.GroupByConversation} {
		m.applySettings(local.TUISettings{WorkerGrouping: mode}, nil)
		m = shortcut(m, tea.KeyCtrlG)
		if m.hasSelectedWorker() || m.currentListSelection().kind != subagentRow {
			t.Fatalf("%s changed the native subagent selection", mode)
		}
		find(t, m, "Claude subagents")
	}
}

func TestRenameCanChangeOrClearEachFieldIndependently(t *testing.T) {
	m := testModel(50, 24)
	m.data.Workers[0].Name, m.data.Workers[0].RunLabel = "Scout", "Night"
	m = shortcut(m, tea.KeyF7)
	find(t, m, "Tab switches fields")

	m = shortcut(m, tea.KeyTab)
	m = shortcut(m, tea.KeyCtrlU)
	checkRename := func(input core.RenameInput, name, label *string) {
		t.Helper()
		if input.WorkerID != "w1" || !reflect.DeepEqual(input.Name, name) || !reflect.DeepEqual(input.RunLabel, label) {
			t.Fatalf("unexpected rename input: %+v", input)
		}
	}
	empty := ""
	checkRename(m.rename.input(), nil, &empty)

	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Paste: true, Runes: []rune("\x1b[31mMorning\x1b[0m")})
	m = shortcut(next.(model), tea.KeyShiftTab)
	m = shortcut(m, tea.KeyCtrlU)
	label := "Morning"
	checkRename(m.rename.input(), &empty, &label)

	m = shortcut(m, tea.KeyEsc)
	m = shortcut(m, tea.KeyF7)
	m = shortcut(m, tea.KeyCtrlU)
	checkRename(m.rename.input(), &empty, nil)
}

func TestConversationHeadingKeepsDistinctCodexChatsVisible(t *testing.T) {
	for _, width := range []int{10, 16, 21, 34, 60} {
		for _, hash := range []string{"abcdef12", "abcdef34"} {
			label := conversationLabel(hash+"123456", "Codex · better-orchestrator · "+hash, width)
			if !strings.Contains(label, hash) || lipgloss.Width(label) > width {
				t.Fatalf("width %d lost thread identity in %q", width, label)
			}
		}
	}
}

func TestF2CycleRestoresFoldedConversation(t *testing.T) {
	writeSettingsFixture(t, `{"context_warning_threshold":80}`, 0600)
	m := workerSectionsModel(120, 30)
	key := m.sectionKey(m.selected)
	m.toggleSelectedSection()
	for range 4 {
		m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyF2})
	}
	if !m.foldedSections[key] || m.focusedSection == nil || *m.focusedSection != key {
		t.Fatal("returning to a folded conversation should focus its header")
	}
}

func TestShortRenameDialogShowsActiveRun(t *testing.T) {
	m := testModel(50, 7)
	m.data.Workers[0].RunLabel = "Nightly"
	m = shortcut(m, tea.KeyF7)
	m = shortcut(m, tea.KeyTab)
	find(t, m, "Run label")
	find(t, m, "Nightly")
}

func TestPrivateCodexTabsKeepTheirThreadSuffix(t *testing.T) {
	m := testModel(140, 30)
	for i, hash := range []string{"1234abcd", "abcd1234"} {
		m.sessions[i].info.ID = hash + "987654321"
		m.sessions[i].info.Label = "Codex · better-orchestrator · " + hash
	}
	for _, suffix := range []string{"1234abcd", "abcd1234"} {
		if !strings.Contains(ansi.Strip(m.header()), suffix) {
			t.Fatalf("missing %s in %s", suffix, m.header())
		}
	}
}

func TestRunSectionHeadingShowsTheRunSumOrSaysNotReported(t *testing.T) {
	m := testModel(120, 24)
	m.settings = &local.TUISettings{WorkerGrouping: local.GroupByRun}
	m.data.Workers[0].RunLabel, m.data.Workers[1].RunLabel = "Release audit", "Earlier run"
	m.data.RunCosts = map[string]core.CostSum{"Release audit": {Summary: "codex 3,000 in, 300 out tokens"}}

	headings := map[string]string{}
	for _, section := range m.workerSections() {
		headings[section.key.value] = ansi.Strip(m.sectionHeading(section, 120))
	}

	if !strings.Contains(headings["Release audit"], "Release audit · codex 3,000 in, 300 out tokens") {
		t.Errorf("heading of the run with a sum = %q", headings["Release audit"])
	}
	if !strings.Contains(headings["Earlier run"], "Earlier run · not reported") {
		t.Errorf("heading of the run an older service sends no sum for = %q", headings["Earlier run"])
	}

	m.settings = &local.TUISettings{WorkerGrouping: local.GroupByState}
	for _, section := range m.workerSections() {
		if heading := ansi.Strip(m.sectionHeading(section, 120)); strings.Contains(heading, "tokens") {
			t.Errorf("a state heading shows a run sum: %q", heading)
		}
	}
}

func TestSectionHeaderCountsUseTheGlyphsOfTheirCards(t *testing.T) {
	m := testModel(120, 24)
	m.settings = &local.TUISettings{WorkerGrouping: local.GroupByRun}
	m.readResults = map[string]bool{"r1": true, "r3": true}
	m.data.Workers[0].Status = "working"

	heading := ansi.Strip(m.sectionHeading(m.workerSections()[0], 60))
	for _, want := range []string{stateWorking.glyph() + " 1 working", stateReady.glyph() + " 1 ready"} {
		if !strings.Contains(heading, want) {
			t.Errorf("the header lacks %q: %q", want, heading)
		}
	}
	if glyph := m.workerState(m.data.Workers[1]).glyph(); glyph != stateReady.glyph() {
		t.Errorf("the ready worker's card shows %q", glyph)
	}
}

func TestGroupedDecisionPreservesShortNames(t *testing.T) {
	m := cardModel(120, 30, local.GroupByConversation)
	w := m.data.Workers[1]
	w.Name = "project-two-worker"
	for _, action := range []string{"approval", "answer"} {
		w.Status = "awaiting " + action
		title := ansi.Strip(m.groupedWorkerEntry(w, m.cardInfo(w), 37, true, " •")[0])
		if !strings.Contains(title, w.Name+" "+action) || lipgloss.Width(title) != 37 {
			t.Errorf("decision for %q = %q", action, title)
		}
	}
}
