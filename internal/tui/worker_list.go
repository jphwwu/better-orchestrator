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

	if m.workerGrouping() == local.GroupByState {
		return rows + len(stateLabels)
	}

	return rows + len(keys)
}

func (m model) workerListItems() []workerListItem {
	sections := m.workerSections()
	agents := m.claudeSubagents()
	items := make([]workerListItem, 0, len(m.data.Workers)+len(sections)+len(agents))
	appendWorker := func(index int) {
		items = append(items, workerListItem{index: index,
			selection: workerListSelection{kind: workerRow, id: m.data.Workers[index].ID}})
	}

	if len(sections) == 0 {
		for index := range m.data.Workers {
			appendWorker(index)
		}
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
		items = append(items, workerListItem{index: index,
			selection: workerListSelection{kind: subagentRow, id: agent.ID}})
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
	items := m.workerListItems()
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

	selection := m.currentListSelection()
	selected := slices.IndexFunc(items, func(item workerListItem) bool { return item.selection == selection })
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
	row, rows    int
	nativeHeader bool
	selected     bool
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

	first := 0
	if selected := slices.IndexFunc(items, func(item workerListItem) bool { return item.selection == selection }); selected >= 0 {
		first = selected
		used := itemRows(items[first])
		if items[first].selection.kind == subagentRow {
			used += headingRows
		}
		for first > 0 && used+itemRows(items[first-1]) <= available {
			first--
			used += itemRows(items[first])
		}
	}

	var entries []workerListEntry
	row := 0
	nativeHeader := false
	for _, item := range items[first:] {
		rows := itemRows(item)
		header := item.selection.kind == subagentRow && !nativeHeader && headingRows > 0
		if header {
			row += headingRows
		}
		if row+rows > available && len(entries) > 0 {
			break
		}

		entries = append(entries, workerListEntry{workerListItem: item, row: row, rows: rows,
			nativeHeader: header, selected: item.selection == selection})
		nativeHeader = nativeHeader || header
		row += rows
	}

	return entries
}

// screenNeighbours are the IDs of the workers shown around the selected
// worker, in the order of the screen: first those below it, then those above
// it, nearest first. Sections folded away and the section rows are skipped,
// as with the arrow keys; the Inbox table lists its own rows. The result is
// empty when no worker is selected.
func (m model) screenNeighbours() []string {
	if !m.hasSelectedWorker() {
		return nil
	}

	var order []int
	if m.inboxShown() {
		order = m.inboxRows()
	} else {
		for _, item := range m.workerListItems() {
			if item.selection.kind == workerRow {
				order = append(order, item.index)
			}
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
