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
	kind    workerListKind
	id      string
	section workerSectionKey
}

type workerListItem struct {
	selection workerListSelection
	index     int
	section   *workerSection
}

func (m model) compactWorkerRows() int {
	rows := len(m.data.Workers) * workerEntryRows
	if !m.showsSectionHeaders() {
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

	if mode := m.workerGrouping(); mode == local.GroupByState {
		headings := stateSections
		if keys[workerSectionKey{sessionID: m.current, mode: mode, value: stateLabels[unknownStatus]}] {
			headings++
		}

		return rows + headings
	}

	return rows + len(keys)
}

// workerListItems are the rows of the main screen's list in screen order:
// the section headers with their workers, then the Claude subagents.
func (m model) workerListItems() []workerListItem {
	return m.listItems(m.workerSections(), nil, nil)
}

// listItems lays out sections, or the workers alone when the view has no
// headers, and then the Claude subagents. The main list and the Inbox table
// share it; the Inbox passes sections narrowed to its filter. A nil keepWorker
// or keepAgent keeps all. A subagent's index is its place among all of the
// tab's subagents.
func (m model) listItems(sections []workerSection, keepWorker func(index int) bool, keepAgent func(local.ClaudeSubagent) bool) []workerListItem {
	agents := m.claudeSubagents()
	items := make([]workerListItem, 0, len(m.data.Workers)+len(sections)+len(agents))
	appendWorker := func(index int) {
		items = append(items, workerListItem{index: index,
			selection: workerListSelection{kind: workerRow, id: m.data.Workers[index].ID}})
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

	for i := range sections {
		section := &sections[i]
		items = append(items, workerListItem{section: section,
			selection: workerListSelection{kind: sectionRow, section: section.key}})
		if m.foldedSections[section.key] {
			continue
		}

		for _, worker := range section.workers {
			appendWorker(worker.index)
		}
	}

	for index, agent := range agents {
		if keepAgent == nil || keepAgent(agent) {
			items = append(items, workerListItem{index: index,
				selection: workerListSelection{kind: subagentRow, id: agent.ID}})
		}
	}

	return items
}

func (m model) currentListSelection() workerListSelection {
	if m.focusedSection != nil {
		return workerListSelection{kind: sectionRow, section: *m.focusedSection}
	}
	if m.hasSelectedWorker() {
		return workerListSelection{kind: workerRow, id: m.data.Workers[m.selected].ID}
	}
	if agent, selected := m.selectedClaudeSubagent(); selected {
		return workerListSelection{kind: subagentRow, id: agent.ID}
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
		m.focusSection(item.section.key)
		return
	}

	m.selectListItem(item)
}

func (m *model) selectListItem(item workerListItem) {
	switch item.selection.kind {
	case sectionRow:
		m.toggleWorkerSection(item.section.key)
	case workerRow:
		m.selectWorker(item.index)
	case subagentRow:
		m.selectClaudeSubagent(item.selection.id)
	}
}

func (m *model) selectClaudeSubagent(id string) {
	if id == m.selectedNative {
		return
	}

	m.selectedNative = id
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

func (m model) workerListEntries(g geometry) []workerListEntry {
	items := m.workerListItems()
	selection := m.currentListSelection()
	available := max(1, g.workers.h-2)
	workerRows := g.workerRows()
	headingRows := min(1, available-1)
	nativeRows := min(nativeEntryRows, available-headingRows)
	if m.showsSectionHeaders() || (len(m.claudeSubagents()) > 0 && available < workerRows+headingRows+nativeRows) {
		workerRows = workerEntryRows
	}

	itemRows := func(item workerListItem) int {
		switch item.selection.kind {
		case sectionRow:
			return 1
		case subagentRow:
			return nativeRows
		default:
			return workerRows
		}
	}

	headed := func(index, first int) bool {
		return headingRows > 0 && items[index].selection.kind == subagentRow && (index == first || m.startsConversation(items, index))
	}

	first := 0
	if selected := slices.IndexFunc(items, func(item workerListItem) bool { return item.selection == selection }); selected >= 0 {
		rowsFrom := func(first int) int {
			used := 0
			for index := first; index <= selected; index++ {
				used += itemRows(items[index])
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
		rows := itemRows(item)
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
		if item.selection.kind == workerRow {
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
