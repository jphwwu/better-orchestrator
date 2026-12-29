package tui

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

// inboxGroupsModel is the Inbox with workers of two conversations and an
// unowned worker, as workerSectionsModel lays them out, and two Claude
// subagents: one running and one finished after two minutes and five seconds.
//
// Screen order by conversation: unread, w1, younger-working, older-ready,
// younger-ready | w2 | unowned. Start order: w1, w2, unowned,
// younger-working, older-ready, unread, younger-ready.
func inboxGroupsModel(width, height int) model {
	m := workerSectionsModel(width, height)
	started := time.Now().Add(-10 * time.Minute)
	m.sessions[0].subagents = []local.ClaudeSubagent{
		{ID: "agent-run", Type: "Explore", Description: "Find the parser", StartedAt: started, LastEventAt: time.Now()},
		{ID: "agent-done", Type: "Plan", Description: "Design the cache", StartedAt: started,
			LastEventAt: started.Add(125 * time.Second), FinishedAt: started.Add(125 * time.Second)},
	}
	m.inboxOpen = true

	return m
}

// yOf is the screen row of the first line that contains text, or -1.
func yOf(m model, text string) int {
	for y, line := range screen(m) {
		if strings.Contains(line, text) {
			return y
		}
	}

	return -1
}

// assertOrder fails unless every text is on the screen, each below the one
// before it.
func assertOrder(t *testing.T, m model, texts ...string) {
	t.Helper()
	previous := -1
	for _, text := range texts {
		y := yOf(m, text)
		if y < 0 {
			t.Fatalf("%dx%d: the screen lacks %q:\n%s", m.width, m.height, text, strings.Join(screen(m), "\n"))
		}
		if y <= previous {
			t.Fatalf("%dx%d: %q is on row %d, not below row %d:\n%s", m.width, m.height, text, y, previous, strings.Join(screen(m), "\n"))
		}
		previous = y
	}
}

func assertAbsent(t *testing.T, m model, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if y := yOf(m, text); y >= 0 {
			t.Fatalf("%dx%d: the screen shows %q on row %d:\n%s", m.width, m.height, text, y, strings.Join(screen(m), "\n"))
		}
	}
}

func TestInboxTableGroupsRowsByConversationAtEveryWidth(t *testing.T) {
	for _, width := range []int{150, 80, 50} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			withoutSettings(t)
			m := inboxGroupsModel(width, 60)
			assertOrder(t, m,
				"▾ First", "unread", "younger-working", "older-ready", "younger-ready",
				"▾ Second", "docs",
				"▾ No conversation", "unowned",
				"Claude subagents", "Explore", "Plan")

			// The headers are the main list's headers: the same label, counts and order.
			for _, section := range m.workerSections() {
				heading := strings.TrimSpace(ansi.Strip(m.sectionHeading(section, width)))
				if yOf(m, heading) < 0 {
					t.Errorf("the Inbox lacks the main list's header %q:\n%s", heading, strings.Join(screen(m), "\n"))
				}
			}
			fitsTheTerminal(t, m)
		})
	}
}

func TestInboxTableFollowsEveryGroupingView(t *testing.T) {
	withoutSettings(t)
	for _, tc := range []struct {
		mode local.WorkerGrouping
		want []string
	}{
		{local.GroupByState, []string{"▾ Unread results", "unread", "▾ Working", "younger-working", "▾ Ready, read", "older-ready"}},
		{local.GroupByRun, []string{"▾ No run label"}},
		{local.GroupByConversation, []string{"▾ First", "▾ Second", "▾ No conversation"}},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			m := inboxGroupsModel(120, 60)
			m.settings = &local.TUISettings{WorkerGrouping: tc.mode}
			assertOrder(t, m, tc.want...)
			for _, section := range m.workerSections() {
				if heading := strings.TrimSpace(ansi.Strip(m.sectionHeading(section, 120))); yOf(m, heading) < 0 {
					t.Errorf("the Inbox lacks the main list's header %q", heading)
				}
			}
		})
	}
}

func TestInboxFlatViewHasNoHeadersAndKeepsStartOrder(t *testing.T) {
	withoutSettings(t)
	m := inboxGroupsModel(120, 60)
	m.settings = &local.TUISettings{WorkerGrouping: local.GroupFlat}

	workers := m.geometry().workers
	table := strings.Join(screen(m)[workers.y:workers.y+workers.h], "\n")
	for _, header := range []string{"▾ ", "▸ First", "▸ Second", "No conversation"} {
		if strings.Contains(table, header) {
			t.Errorf("the flat Inbox shows worker section %q:\n%s", header, table)
		}
	}
	assertOrder(t, m, "api", "docs", "unowned", "younger-working", "older-ready", "◐  unread", "younger-ready", "Claude subagents", "Explore")
}

func TestInboxHeaderCountsAndFoldStateAreTheMainScreens(t *testing.T) {
	withoutSettings(t)
	m := inboxGroupsModel(120, 60)

	// Ctrl+G on the selected worker folds its section and focuses the header.
	m.selectWorker(workerIndexByID(m, "older-ready"))
	m = shortcut(m, tea.KeyCtrlG)
	if m.focusedSection == nil || m.focusedSection.value != "first" || !m.foldedSections[*m.focusedSection] {
		t.Fatal("Ctrl+G on the Inbox did not fold the section of the selected worker")
	}
	find(t, m, "▌▸ First")
	assertAbsent(t, m, "younger-working", "older-ready")
	assertOrder(t, m, "▌▸ First", "▾ Second", "docs", "▾ No conversation")

	// The main screen shows the same fold, and a fold made there shows in the Inbox.
	main := m
	main.inboxOpen = false
	find(t, main, "▌▸ First")
	main.foldedSections = map[workerSectionKey]bool{
		{sessionID: m.current, mode: local.GroupByConversation, value: "second"}: true,
	}
	shared := main
	shared.inboxOpen = true
	find(t, shared, "▸ Second")
	assertAbsent(t, shared, "docs")

	// Ctrl+G again unfolds and selects the worker that was selected in the section.
	m = shortcut(m, tea.KeyCtrlG)
	if selectedID(m) != "older-ready" {
		t.Fatalf("Ctrl+G on a folded header selected %q after it unfolded the section", selectedID(m))
	}
	find(t, m, "younger-working")
}

func TestClickOnAnInboxHeaderFoldsAndUnfoldsItsSection(t *testing.T) {
	withoutSettings(t)
	m := inboxGroupsModel(120, 60)

	x, y := find(t, m, "▾ Second")
	m = click(m, x, y)
	if !m.foldedSections[workerSectionKey{sessionID: m.current, mode: local.GroupByConversation, value: "second"}] {
		t.Fatal("a click on the header did not fold the section")
	}
	assertAbsent(t, m, "docs")
	find(t, m, "▸ Second")

	x, y = find(t, m, "▸ Second")
	m = click(m, x, y)
	find(t, m, "▾ Second")
	find(t, m, "docs")
}

func TestArrowKeysFoldTheFocusedHeaderOnTheInbox(t *testing.T) {
	withoutSettings(t)
	m := inboxGroupsModel(120, 60)
	m.selectWorker(workerIndexByID(m, "unread"))
	m = focusFirstHeader(t, m)
	key := *m.focusedSection
	find(t, m, "▌▾ First")

	m = shortcut(m, tea.KeyLeft)
	if !m.foldedSections[key] || m.focusedSection == nil || *m.focusedSection != key || m.hasSelectedWorker() {
		t.Fatal("Left on the focused header did not fold it and keep the focus")
	}
	find(t, m, "▌▸ First")
	assertAbsent(t, m, "younger-working")

	m = shortcut(m, tea.KeyLeft)
	if !m.foldedSections[key] {
		t.Fatal("Left on a folded header changed it")
	}

	m = shortcut(m, tea.KeyRight)
	if m.foldedSections[key] || m.focusedSection == nil || *m.focusedSection != key {
		t.Fatal("Right on the folded header did not unfold it and keep the focus")
	}
	find(t, m, "▌▾ First")

	// Down from the unfolded header selects the section's first worker.
	m = shortcut(m, tea.KeyDown)
	if selectedID(m) != "unread" {
		t.Fatalf("Down from the header selected %q", selectedID(m))
	}
}

func TestArrowKeysMoveTheDraftCursorWithAWorkerSelectedOnTheInbox(t *testing.T) {
	withoutSettings(t)
	m := inboxGroupsModel(120, 60)
	m.selectWorker(workerIndexByID(m, "unread"))
	for _, r := range "abc" {
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = next.(model)
	}

	m = shortcut(m, tea.KeyLeft)
	m = shortcut(m, tea.KeyLeft)
	if got := m.drafts["unread"].cursor; got != 1 {
		t.Fatalf("cursor after two Left = %d, want 1", got)
	}
	if len(m.foldedSections) != 0 {
		t.Fatal("Left folded a section while a worker was selected")
	}
}

func TestCtrlGDoesNothingOnAFlatInbox(t *testing.T) {
	withoutSettings(t)
	m := inboxGroupsModel(120, 60)
	m.settings = &local.TUISettings{WorkerGrouping: local.GroupFlat}
	m.selectWorker(0)

	m = shortcut(m, tea.KeyCtrlG)
	if len(m.foldedSections) != 0 || m.focusedSection != nil || !m.hasSelectedWorker() {
		t.Fatal("Ctrl+G folded something in the flat view")
	}
}

func TestInboxFilterKeepsOnlyRowsThatNeedReadingAndDropsEmptySections(t *testing.T) {
	withoutSettings(t)
	m := inboxGroupsModel(120, 60)
	m.inboxNeedsReading = true
	m.selectInboxRow()

	// unread has an unread result, younger-working and w1 work, w2 has an
	// unread result; older-ready, younger-ready and unowned need nothing.
	assertOrder(t, m, "▾ First", "◐  unread", "younger-working", "▾ Second", "docs", "Claude subagents", "Explore")
	assertAbsent(t, m, "older-ready", "younger-ready", "unowned", "No conversation", "Plan")

	// The header counts what the table shows: two working (w1 and
	// younger-working) and one unread reply, and no ready worker.
	section := m.inboxSections()[0]
	if section.working != 2 || section.waiting != 1 || section.ready != 0 || len(section.workers) != 3 {
		t.Fatalf("filtered section = working %d, waiting %d, ready %d, workers %d", section.working, section.waiting, section.ready, len(section.workers))
	}

	// The same sections without the filter: all of them.
	m.inboxNeedsReading = false
	find(t, m, "older-ready")
	find(t, m, "▾ No conversation")
	find(t, m, "Plan")
}

func TestInboxFilterLeavesOutEveryHeaderWhenNothingNeedsReading(t *testing.T) {
	withoutSettings(t)
	m := inboxGroupsModel(120, 60)
	for index := range m.data.Workers {
		m.data.Workers[index].Status = "ready"
		for _, id := range m.data.Workers[index].RequestIDs {
			request := m.data.Requests[id]
			request.ResultRead, request.Status = true, "completed"
			m.data.Requests[id] = request
		}
	}
	m.sessions[0].subagents = m.sessions[0].subagents[1:]
	m.inboxNeedsReading = true
	m.focusedSection, m.selected = nil, len(m.data.Workers)
	m.selectedNative = ""

	assertAbsent(t, m, "▾ First", "▾ Second", "Claude subagents", "Plan")
	find(t, m, "WORKERS · active & unread 0")
}

func TestInboxStateViewDropsEmptyStateSectionsOnlyWithTheFilter(t *testing.T) {
	withoutSettings(t)
	m := inboxGroupsModel(120, 60)
	m.settings = &local.TUISettings{WorkerGrouping: local.GroupByState}
	for index := range m.data.Workers {
		m.data.Workers[index].Status = "ready"
		for _, id := range m.data.Workers[index].RequestIDs {
			request := m.data.Requests[id]
			request.ResultRead, request.Status = true, "completed"
			m.data.Requests[id] = request
		}
	}
	m.selectWorker(0)

	// Without the filter the main list shows the three fixed sections, so does the Inbox.
	assertOrder(t, m, "▾ Unread results", "▾ Working", "▾ Ready, read", "api")
	m.inboxNeedsReading = true
	m.selected = len(m.data.Workers)
	assertAbsent(t, m, "▾ Unread results", "▾ Working", "▾ Ready, read")
}

func TestInboxSubagentRowsShowGlyphNameStateAndTimeWithEmptyOtherColumns(t *testing.T) {
	withoutSettings(t)
	m := inboxGroupsModel(150, 60)

	assertOrder(t, m, "Claude subagents", "Explore · Find the parser", "Plan · Design the cache")
	done := screen(m)[yOf(m, "Plan · Design the cache")]
	for _, want := range []string{"○", "finished", "2:05"} {
		if !strings.Contains(done, want) {
			t.Errorf("the finished subagent row lacks %q: %q", want, done)
		}
	}
	running := screen(m)[yOf(m, "Explore · Find the parser")]
	if !strings.Contains(running, "●") || !strings.Contains(running, "running") || !regexp.MustCompile(`\d+:\d\d`).MatchString(running) {
		t.Errorf("the running subagent row lacks glyph, state or time: %q", running)
	}
	// No dash and no model, role, runtime, branch, changes or context on a subagent's row.
	for _, line := range []string{done, running} {
		if strings.Contains(line, "—") || strings.Contains(line, "codex") || strings.Contains(line, "%") {
			t.Errorf("a subagent row shows a worker column: %q", line)
		}
	}
}

func TestEnterOnAnInboxSubagentOpensItsHistory(t *testing.T) {
	withoutSettings(t)
	m := inboxGroupsModel(120, 70)
	m.sessions[0].subagents[0].LastMessage = "Found the parser in internal/parse.\n" + strings.Repeat("More detail.\n", 80)
	m.selectWorker(workerIndexByID(m, "unowned"))

	// Down from the last worker of the table selects the first subagent.
	m = shortcut(m, tea.KeyDown)
	if agent, ok := m.selectedClaudeSubagent(); !ok || agent.ID != "agent-run" || m.hasSelectedWorker() {
		t.Fatalf("Down from the last worker selected %+v (worker %v)", agent, m.hasSelectedWorker())
	}
	find(t, m, "Agent ID · agent-run")
	find(t, m, "▌ ●  Explore")

	// Enter shows the history from its start, after it was scrolled.
	m = shortcut(m, tea.KeyPgDown)
	if m.offset == 0 {
		t.Fatal("PgDn did not scroll the subagent's history")
	}
	assertAbsent(t, m, "Found the parser in internal/parse.")
	m = shortcut(m, tea.KeyEnter)
	if m.offset != 0 {
		t.Fatalf("Enter left the history at offset %d", m.offset)
	}
	find(t, m, "Claude subagent")
	find(t, m, "Found the parser in internal/parse.")

	// A click on the second subagent opens its history too.
	x, y := find(t, m, "Plan · Design the cache")
	m = click(m, x, y)
	find(t, m, "Agent ID · agent-done")

	// Up passes the first subagent and returns to the last worker.
	m = shortcut(m, tea.KeyUp)
	m = shortcut(m, tea.KeyUp)
	if selectedID(m) != "unowned" {
		t.Fatalf("Up from the subagent selected %q", selectedID(m))
	}
}

func TestInboxFilterHidesFinishedSubagentsButKeepsTheSelectedOne(t *testing.T) {
	withoutSettings(t)
	m := inboxGroupsModel(120, 60)
	m.inboxNeedsReading = true

	find(t, m, "Explore")
	assertAbsent(t, m, "Plan")

	// A finished subagent the user selected stays until the selection moves.
	m.selectClaudeSubagent("agent-done")
	find(t, m, "Plan · Design the cache")
	m = shortcut(m, tea.KeyUp)
	assertAbsent(t, m, "Plan")
}

func TestInboxArrowsWalkTheGroupedTableInScreenOrder(t *testing.T) {
	withoutSettings(t)
	m := inboxGroupsModel(120, 60)
	m.selectWorker(workerIndexByID(m, "unread"))

	var walked []string
	for range 9 {
		m = shortcut(m, tea.KeyDown)
		switch {
		case m.hasSelectedWorker():
			walked = append(walked, selectedID(m))
		case m.selectedNative != "":
			walked = append(walked, m.selectedNative)
		}
	}

	want := []string{"w1", "younger-working", "older-ready", "younger-ready", "w2", "unowned", "agent-run", "agent-done", "agent-done"}
	if !slices.Equal(walked, want) {
		t.Fatalf("Down walked %v, want %v", walked, want)
	}
}

func TestInboxSelectionAfterClosingFollowsTheGroupedTable(t *testing.T) {
	m := inboxGroupsModel(120, 60)

	// Screen order: unread, w1, younger-working, older-ready, younger-ready | w2 | unowned.
	closeInARow(t, m, "w1", "younger-working", "older-ready", "younger-ready", "w2", "unowned")
	closeInARow(t, m, "unowned", "w2", "younger-ready", "older-ready")

	// With the filter, only the rows that need reading count: unread, w1,
	// younger-working | w2.
	m.inboxNeedsReading = true
	closeInARow(t, m, "unread", "w1", "younger-working", "w2")
	closeInARow(t, m, "w2", "younger-working", "w1", "unread")

	// A folded section is skipped, as it is on the main screen.
	m.inboxNeedsReading = false
	m = selectByID(t, m, "w2")
	m.foldedSections = map[workerSectionKey]bool{{sessionID: m.current, mode: local.GroupByConversation, value: ""}: true}
	m = withoutWorker(m, "w2")
	if got := selectedID(m); got != "younger-ready" {
		t.Fatalf("selection after closing w2 above a folded section = %q, want younger-ready", got)
	}
}

func TestInboxSelectionAfterClosingFollowsTheFlatTable(t *testing.T) {
	m := inboxGroupsModel(120, 60)
	m.settings = &local.TUISettings{WorkerGrouping: local.GroupFlat}

	// Start order: w1, w2, unowned, younger-working, older-ready, unread, younger-ready.
	closeInARow(t, m, "w2", "unowned", "younger-working", "older-ready")
}

func TestInboxGroupedTableFitsEveryWidthWithAFoldedSection(t *testing.T) {
	for _, width := range []int{150, 80, 50} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			withoutSettings(t)
			m := inboxGroupsModel(width, 40)
			m.foldedSections = map[workerSectionKey]bool{
				{sessionID: m.current, mode: local.GroupByConversation, value: "first"}: true,
			}
			m.reconcileWorkerSections()

			find(t, m, "▸ First")
			find(t, m, "▾ Second")
			find(t, m, "▾ No conversation")
			find(t, m, "Claude subagents")
			assertAbsent(t, m, "younger-working")
			fitsTheTerminal(t, m)
			if text := strings.Join(screen(m), "\n"); strings.Contains(text, "—") && width == 50 {
				t.Logf("dash at %d columns:\n%s", width, text)
			}
		})
	}
}

func TestInboxGroupedTableScrollsToKeepTheSelectionVisible(t *testing.T) {
	withoutSettings(t)
	m := inboxGroupsModel(80, 24)
	m.selectWorker(workerIndexByID(m, "unowned"))
	find(t, m, "▌ ○  unowned")

	m = shortcut(m, tea.KeyDown)
	find(t, m, "▌ ●  Explore")
	fitsTheTerminal(t, m)
}

func TestInboxHelpListsHowToSelectHeadersAndSubagents(t *testing.T) {
	var text []string
	for _, group := range helpGroups() {
		if group.title != "Inbox" {
			continue
		}
		for _, entry := range group.entries {
			text = append(text, entry.label)
		}
	}
	if joined := strings.Join(text, "\n"); !strings.Contains(joined, "header") || !strings.Contains(joined, "subagent") {
		t.Fatalf("the Inbox help does not mention headers and subagents:\n%s", joined)
	}
}

func TestInboxKeepsTheWholeStateWordWhenColumnsShrink(t *testing.T) {
	withoutSettings(t)
	m := inboxGroupsModel(80, 60)
	for index := range m.data.Workers {
		m.data.Workers[index].ModelSettings = codex.ModelSettings{Model: "fixture-model", Effort: "low"}
		m.data.Workers[index].Role = "read-only"
	}

	// The model gives its room before the state word is cut.
	row := screen(m)[yOf(m, "◐  unread")]
	if !strings.Contains(row, "ready, unread") {
		t.Fatalf("the state word is cut at 80 columns: %q", row)
	}
	fitsTheTerminal(t, m)
}

func TestInboxSubagentNameGrowsWithTheWidth(t *testing.T) {
	withoutSettings(t)
	description := strings.Repeat("the parser entry points ", 6)
	cut := func(width int) int {
		m := inboxGroupsModel(width, 60)
		m.sessions[0].subagents[0].Description = description
		line := screen(m)[yOf(m, "Explore · ")]
		return len([]rune(strings.TrimSpace(line)))
	}

	if narrow, wide := cut(80), cut(150); wide <= narrow {
		t.Fatalf("a subagent's row takes %d cells at 150 columns and %d at 80", wide, narrow)
	}
}

func TestShortInboxShowsAdjacentWorkersAndKeepsTheConversation(t *testing.T) {
	withoutSettings(t)
	m := inboxGroupsModel(60, 17)
	const body = 13
	view := m.inboxTop(m.width, body)
	if len(view.rows) < 4 || body-len(view.lines) < inboxConversationRows {
		t.Fatalf("want a group and three rows beside the conversation, got %d rows in %d lines", len(view.rows), len(view.lines))
	}
}
