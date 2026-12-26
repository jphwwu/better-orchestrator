package tui

import (
	"slices"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

// The Inbox table groups its rows by the F2 view of the main screen. It does
// not group them itself: the sections come from workerSections, the fold state
// is the main screen's, and listItems lays them out. The Inbox only narrows
// the sections to its filter and adds the columns of a subagent's row.

// subagentNameCells is the most a subagent's name takes of the NAME column, so
// that a long description does not squeeze the other columns: a fifth of
// the width, and at least 16 cells.
func (m model) subagentNameCells() int {
	return max(16, m.width/5)
}

// inboxKeeps reports whether the table lists the worker at index: every worker,
// or with the filter on the workers that need reading and the selected one, so
// that the conversation below always belongs to a row.
func (m model) inboxKeeps(index int) bool {
	if !m.inboxNeedsReading {
		return true
	}

	return m.needsReading(m.data.Workers[index]) || m.hasSelectedWorker() && index == m.selected
}

// inboxKeepsAgent reports whether the table lists the subagent. The filter
// hides the finished and the lost ones, but not the one the user selected.
func (m model) inboxKeepsAgent(agent local.ClaudeSubagent) bool {
	if !m.inboxNeedsReading || agent.FinishedAt.IsZero() && !agent.Lost {
		return true
	}

	selected, ok := m.selectedClaudeSubagent()
	return ok && selected.ID == agent.ID
}

// inboxSections are the main list's sections, narrowed to the workers the
// table lists. With the filter on, a section without such a worker is left
// out, except the focused one, which the selection keeps in view.
func (m model) inboxSections() []workerSection {
	sections := m.workerSections()
	if !m.inboxNeedsReading {
		return sections
	}

	narrowed := sections[:0]
	for _, section := range sections {
		section = m.narrowSection(section)
		if len(section.workers) > 0 || m.focusedSection != nil && *m.focusedSection == section.key {
			narrowed = append(narrowed, section)
		}
	}

	return narrowed
}

// narrowSection keeps the section's label, order and place, and counts only
// the workers the table lists, so that a header never counts a row it hides.
func (m model) narrowSection(section workerSection) workerSection {
	workers, start := section.workers, section.start
	section.workers = nil
	section.working, section.waiting, section.ready, section.unknown = 0, 0, 0, 0
	section.markers = attentionCounts{}
	for _, entry := range workers {
		if !m.inboxKeeps(entry.index) {
			continue
		}

		worker := m.data.Workers[entry.index]
		_, counts := m.listStateOf(worker)
		section.addWorker(worker, entry, counts)
	}

	section.start = start
	return section
}

// inboxItems are the rows of the table in screen order: the section headers
// with their workers, or the workers alone in the flat view, then the Claude
// subagents.
func (m model) inboxItems() []workerListItem {
	return m.listItems(m.inboxSections(), m.inboxKeeps, m.inboxKeepsAgent)
}

// listedWorkers are the workers of the section that the open screen lists: all
// of them on the main screen, those the filter lets through on the Inbox.
func (m model) listedWorkers(section workerSection) []sectionWorker {
	if !m.inboxShown() {
		return section.workers
	}

	return slices.DeleteFunc(slices.Clone(section.workers), func(entry sectionWorker) bool { return !m.inboxKeeps(entry.index) })
}

// selectedTableRow is the row of the selected worker or subagent in the
// table's columns: a worker's index, or the number of workers plus the
// subagent's place. It is -1 while a header or nothing is selected.
func (m model) selectedTableRow() int {
	selection := m.currentListSelection()
	switch selection.kind {
	case workerRow:
		return m.selected
	case subagentRow:
		if index := slices.IndexFunc(m.claudeSubagents(), func(agent local.ClaudeSubagent) bool { return agent.ID == selection.id }); index >= 0 {
			return len(m.data.Workers) + index
		}
	}

	return -1
}

// tableRow is the item's row in the table's columns, see selectedTableRow.
func (m model) tableRow(item workerListItem) int {
	if item.selection.kind == subagentRow {
		return len(m.data.Workers) + item.index
	}

	return item.index
}

// subagentName is the type and the description of a subagent.
func subagentName(agent local.ClaudeSubagent) string {
	name := oneLine(agent.Type)
	if name == "" {
		name = oneLine(agent.ID)
	}
	if description := oneLine(agent.Description); description != "" {
		name += " · " + description
	}

	return name
}

// subagentCell is the text of a subagent's row in the column with the title:
// the glyph, the name, the state and the time. The other columns have nothing
// for a subagent and stay empty.
func (m model) subagentCell(title string, agent local.ClaudeSubagent) string {
	status, end := subagentStatus(agent, m.now())
	switch title {
	case "":
		return statusGlyph(status)
	case "NAME":
		return ansi.Truncate(subagentName(agent), m.subagentNameCells(), "…")
	case "STATE":
		return status
	case "TIME":
		if agent.StartedAt.IsZero() {
			return ""
		}

		return formatElapsed(end.Sub(agent.StartedAt))
	default:
		return ""
	}
}

// subagentCellStyle styles a subagent's cell: the glyph and the state in the
// color of the status, as on the main screen, and the name in bold while the
// row is selected.
func (m model) subagentCellStyle(title string, agent local.ClaudeSubagent, text string, selected bool) string {
	s := m.theme()
	status, _ := subagentStatus(agent, m.now())
	switch title {
	case "", "STATE":
		return lipgloss.NewStyle().Foreground(s.statusColor(status)).Render(text)
	case "NAME":
		if selected {
			return s.bold.Render(text)
		}

		return s.text.Render(text)
	default:
		return s.muted.Render(text)
	}
}
