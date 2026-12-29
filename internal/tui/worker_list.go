package tui

import (
	"slices"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

type workerListKind uint8

const (
	workerRow workerListKind = iota + 1
	sectionRow
	subagentRow
)

type workerListSelection struct {
	kind                      workerListKind
	sessionID, conversationID string
	id                        string
	section                   workerSectionKey
}

type workerListItem struct {
	service   serviceIdentity
	selection workerListSelection
	index     int
	section   *workerSection
}

func (m model) compactWorkerRows() int {
	rows := len(m.data.Workers) * workerEntryRows
	if !m.showsSectionHeaders() {
		return rows
	}

	if m.workerGrouping() == local.GroupByState {
		sections := m.workerSections()
		rows := len(sections)
		for _, section := range sections {
			if !m.foldedSections[section.key] {
				rows += len(section.workers) * workerEntryRows
			}
		}
		return rows
	}

	keys := make(map[workerSectionKey]bool)
	for index := range m.data.Workers {
		key := m.sectionKey(index)
		keys[key] = true
		if m.foldedSections[key] {
			rows -= workerEntryRows
		}
	}

	return rows + len(keys)
}

// workerListItems are the rows of the main screen's list in screen order:
// each section with its workers and matching Claude subagents.
func (m model) workerListItems() []workerListItem {
	if m.workerGrouping() == local.GroupByConversation {
		return m.conversationItems()
	}
	return m.listItems(m.workerSections(), nil, nil)
}

// listItems lays out sections, or the workers alone when the view has no
// headers, and then the Claude subagents. The main list and the Inbox table
// share it; the Inbox passes sections narrowed to its filter. A nil keepWorker
// or keepAgent keeps all. A subagent's index is its place among all of the
// tab's subagents.
func (m model) listItems(sections []workerSection, keepWorker func(index int) bool, keepAgent func(local.ClaudeSubagent) bool) []workerListItem {
	agents := m.claudeSubagents()
	tab, _ := m.currentTab()
	service := tab.identity()
	items := make([]workerListItem, 0, len(m.data.Workers)+len(sections)+len(agents))
	appendWorker := func(index int) {
		items = append(items, workerListItem{service: service, index: index,
			selection: workerListSelection{sessionID: m.current, kind: workerRow, id: m.data.Workers[index].ID}})
	}

	if !m.showsSectionHeaders() {
		if len(sections) == 0 {
			for index := range m.data.Workers {
				if keepWorker == nil || keepWorker(index) {
					appendWorker(index)
				}
			}
		}

		// A grouped view without headers lists the workers in section order.
		for _, section := range sections {
			for _, worker := range section.workers {
				if keepWorker == nil || keepWorker(worker.index) {
					appendWorker(worker.index)
				}
			}
		}

		sections = nil
	}

	linked := make(map[workerSectionKey][]int)
	for index, agent := range agents {
		if key, ok := m.linkedConversation(agent); ok {
			linked[key] = append(linked[key], index)
		}
	}
	appendAgent := func(index int) {
		agent := agents[index]
		items = append(items, workerListItem{service: service, index: index,
			selection: workerListSelection{sessionID: m.current, kind: subagentRow, id: agent.ID, conversationID: agent.ConversationID}})
	}
	for i := range sections {
		section := &sections[i]
		indices := linked[section.key]
		if len(indices) > 0 {
			if section.source == "" || section.source == "Shared" {
				section.source = "Claude"
			}
			delete(linked, section.key)
		}
		items = append(items, workerListItem{service: service, section: section,
			selection: workerListSelection{sessionID: m.current, kind: sectionRow, section: section.key}})
		if m.foldedSections[section.key] {
			continue
		}

		for _, worker := range section.workers {
			appendWorker(worker.index)
		}
		for _, index := range indices {
			appendAgent(index)
		}
	}

	for index, agent := range agents {
		if key, ok := m.linkedConversation(agent); ok && len(linked[key]) == 0 {
			continue
		}
		if keepAgent == nil || keepAgent(agent) {
			appendAgent(index)
		}
	}

	return items
}

func (m model) currentListSelection() workerListSelection {
	if m.focusedSection != nil {
		return workerListSelection{sessionID: m.current, kind: sectionRow, section: *m.focusedSection}
	}
	if m.hasSelectedWorker() {
		return workerListSelection{sessionID: m.current, kind: workerRow, id: m.data.Workers[m.selected].ID}
	}
	if agent, selected := m.selectedClaudeSubagent(); selected {
		return workerListSelection{sessionID: m.current, kind: subagentRow, id: agent.ID, conversationID: agent.ConversationID}
	}

	return workerListSelection{}
}

func (m *model) moveListSelection(step int) {
	m.moveSelection(m.workerListItems(), step)
}

// moveSelection moves the selection by step rows of items, the rows of the
// main list or of the Inbox table.
func (m *model) moveSelection(items []workerListItem, step int) {
	// Up stops at every header, so that a header is reached from above its
	// first worker; Down passes unfolded headers unless it starts on one.
	// Headers of empty sections are skipped: folding them does nothing.
	focused := m.currentListSelection()
	items = slices.DeleteFunc(items, func(item workerListItem) bool {
		if item.selection.kind != sectionRow || item.selection == focused {
			return false
		}

		return len(item.section.workers) == 0 || (step > 0 && !m.foldedSections[item.section.key])
	})
	if len(items) == 0 {
		return
	}

	selected := slices.IndexFunc(items, func(item workerListItem) bool { return item.selection == focused })
	index := min(max(0, selected+step), len(items)-1)
	item := items[index]
	if item.selection.kind == sectionRow {
		if !m.activateListItem(item) {
			return
		}
		m.focusSection(item.section.key)
		return
	}

	m.selectListItem(item)
}

func (m *model) selectListItem(item workerListItem) {
	if !m.activateListItem(item) {
		return
	}
	switch item.selection.kind {
	case sectionRow:
		m.toggleWorkerSection(item.section.key)
	case workerRow:
		for i, worker := range m.data.Workers {
			if worker.ID == item.selection.id {
				m.selectWorker(i)
				return
			}
		}
	case subagentRow:
		m.selectNativeRow(item.selection)
	}
}

func (m *model) selectClaudeSubagent(id string) {
	for _, agent := range m.claudeSubagents() {
		if agent.ID == id {
			m.selectNativeRow(workerListSelection{kind: subagentRow, sessionID: m.current, id: id, conversationID: agent.ConversationID})
			return
		}
	}
}

func (m *model) selectNativeRow(row workerListSelection) {
	if !m.selectionLost && row.id == m.selectedNative && row.conversationID == m.nativeConversation {
		return
	}

	m.selectionLost = false
	m.selectedNative, m.nativeConversation = row.id, row.conversationID
	m.focusedSection = nil
	m.focusedResult, m.offset = "", 0
	m.changes, m.detail = nil, nil
}

type workerListEntry struct {
	workerListItem
	row, rows int
	// heading precedes the first subagent of a conversation, and the first
	// shown row when it is a subagent.
	heading  bool
	selected bool
}

func (item workerListItem) rowsFor(workerRows, nativeRows int) int {
	switch item.selection.kind {
	case sectionRow:
		return 1
	case subagentRow:
		return nativeRows
	default:
		return workerRows
	}
}

func (m model) workerListEntries(g geometry) []workerListEntry {
	items := m.workerListItems()
	selection := m.currentListSelection()
	available := max(1, g.workers.h-2)
	workerRows := g.workerRows()
	headingRows := min(1, available-1)
	nativeRows := min(nativeEntryRows, available-headingRows)
	if m.showsSectionHeaders() || m.workerGrouping() == local.GroupByConversation && m.hasWorkerOverview() ||
		(len(m.claudeSubagents()) > 0 && available < workerRows+headingRows+nativeRows) {
		workerRows = workerEntryRows
	}

	headed := func(index, first int) bool {
		return headingRows > 0 && items[index].selection.kind == subagentRow && (index == first || m.startsConversation(items, index))
	}

	first := 0
	if selected := slices.IndexFunc(items, func(item workerListItem) bool { return item.selection == selection }); selected >= 0 {
		rowsFrom := func(first int) int {
			used := 0
			for index := first; index <= selected; index++ {
				used += items[index].rowsFor(workerRows, nativeRows)
				if headed(index, first) {
					used += headingRows
				}
			}

			return used
		}
		first = selected
		for first > 0 && rowsFrom(first-1) <= available {
			first--
		}
	}

	var entries []workerListEntry
	row := 0
	for index := first; index < len(items); index++ {
		item := items[index]
		rows := item.rowsFor(workerRows, nativeRows)
		heading := headed(index, first)
		if heading {
			row += headingRows
		}
		if row+rows > available && len(entries) > 0 {
			break
		}

		entries = append(entries, workerListEntry{workerListItem: item, row: row, rows: rows,
			heading: heading, selected: item.selection == selection})
		row += rows
	}

	return entries
}

// screenNeighbours are the IDs of the workers shown around the selected
// worker, in the order of the screen: first those below it, then those above
// it, nearest first. Sections folded away and the section rows are skipped,
// as with the arrow keys; the Inbox table lists its own rows, grouped like the
// main list. The result is
// empty when no worker is selected.
func (m model) screenNeighbours() []string {
	if !m.hasSelectedWorker() {
		return nil
	}

	items := m.workerListItems()
	if m.inboxShown() {
		items = m.inboxItems()
	}

	var order []int
	for _, item := range items {
		if item.selection.kind == workerRow && item.selection.sessionID == m.current {
			order = append(order, item.index)
		}
	}

	position := slices.Index(order, m.selected)
	if position < 0 {
		return nil
	}

	var ids []string
	for _, index := range order[position+1:] {
		ids = append(ids, m.data.Workers[index].ID)
	}
	for i := position - 1; i >= 0; i-- {
		ids = append(ids, m.data.Workers[order[i]].ID)
	}

	return ids
}

// firstWorkerOf is the index of the first of the IDs that is still in the
// data, or -1.
func (m model) firstWorkerOf(ids []string) int {
	for _, id := range ids {
		if index := slices.IndexFunc(m.data.Workers, func(w core.Worker) bool { return w.ID == id }); index >= 0 {
			return index
		}
	}

	return -1
}
