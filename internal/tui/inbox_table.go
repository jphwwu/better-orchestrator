package tui

import (
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

const (
	// tableGap is the space between two columns.
	tableGap = 2
)

// tableColumn is one column of the worker table. Its cells are plain text
// that the column cuts to its width and then styles.
type tableColumn struct {
	title string
	// least is the narrowest the column gets before it is left out.
	least int
	// yields orders the columns that give up room when the table is too wide,
	// lowest first; zero never shrinks.
	yields int
	// fromFront cuts a cell from the front, because its end tells cells apart.
	fromFront bool
	// stays keeps the column when the table is too narrow for all of them.
	stays bool
	// dropOrder is when the column leaves a table that is too wide, lowest
	// first; zero leaves after all that have one, from the end.
	dropOrder int
	cells     []string
	style     func(row int, text string) string
	shorten   func(row, width int) string
	// refits has shorten write also a cell that fits, because the column can
	// be wider than the text in cells.
	refits bool
	// wanted is the width the column grows to in room that no column needs.
	wanted int
	width  int
}

func (c tableColumn) natural() int {
	width := lipgloss.Width(c.title)
	for _, cell := range c.cells {
		width = max(width, lipgloss.Width(cell))
	}

	return width
}

func (c tableColumn) cell(row int) string {
	text := c.cells[row]
	if c.refits || lipgloss.Width(text) > c.width {
		if c.shorten != nil {
			text = c.shorten(row, c.width)
		} else if c.fromFront {
			text = ansi.TruncateLeft(text, lipgloss.Width(text)-max(0, c.width-1), "…")
		} else {
			text = ansi.Truncate(text, c.width, "…")
		}
	}

	return fit(c.style(row, text), c.width)
}

// Keep both ends of a truncated name so shared prefixes and suffixes survive.
func fitWorkerName(name string, width int) string {
	name = oneLine(name)
	cells := lipgloss.Width(name)
	if cells <= width {
		return name
	}
	if width < 4 {
		return ansi.Truncate(name, max(0, width), "…")
	}
	left := (width - 1) / 2
	right := width - left - 1
	// A wide character across the cut stays whole, so cut one cell further.
	end := ansi.TruncateLeft(name, cells-right, "")
	for extra := 1; lipgloss.Width(end) > right; extra++ {
		end = ansi.TruncateLeft(name, cells-right+extra, "")
	}
	return ansi.Truncate(name, left, "") + "…" + end
}

// optionalColumn names a column F9 turns on and off. The id is what the
// settings file stores for a hidden column.
type optionalColumn struct{ id, title string }

// optionalColumns are in the order they show. The glyph, NAME and STATE are
// always there.
var optionalColumns = []optionalColumn{
	{"time", "TIME"},
	{"changes", "CHANGES"},
	{"model", "MODEL"},
	{"role", "ROLE"},
	{"runtime", "RUNTIME"},
	{"branch", "BRANCH"},
	{"context", "CONTEXT"},
}

// columnHidden is whether the user turned the optional column off in F9.
func (m model) columnHidden(id string) bool {
	return m.settings != nil && m.settings.HiddenWorkerColumns.Has(id)
}

// anyContextReported is whether a listed worker reports its context usage.
func (m model) anyContextReported() bool {
	for index, worker := range m.data.Workers {
		if percent, _ := m.contextMeter(worker); percent != nil && m.inboxKeeps(index) {
			return true
		}
	}

	return false
}

// workerColumns are the columns for the width, in the order they show:
// glyph, NAME, STATE, then the optional ones the user keeps. fitColumns
// leaves columns out when the table is too wide, BRANCH and CONTEXT first.
// Below 65 columns only the glyph, name, state and time remain. Each column
// has a cell for every worker, by index, and then one for every Claude
// subagent of the tab; only the glyph, NAME, STATE and TIME of a subagent have
// text.
func (m model) workerColumns() []tableColumn {
	s := m.theme()
	workers, agents := m.data.Workers, m.claudeSubagents()
	infos := make([]cardInfo, len(workers))
	stateLeast := 9
	var olderFailures bool
	for index, worker := range workers {
		info := m.cardInfo(worker)
		switch info.state {
		case stateNeedsYou:
			var approval, question bool
			for _, requestID := range worker.RequestIDs {
				request := m.data.Requests[requestID]
				approval = approval || slices.ContainsFunc(request.Approvals, func(a core.Approval) bool { return a.State == "pending" })
				question = question || slices.ContainsFunc(request.Questions, func(q core.Question) bool {
					return q.State == "pending" && len(q.Prompts) != 0
				})
			}
			switch {
			case approval && question:
				info.word = "review + answer"
			case approval:
				info.word = "review approval"
			case question:
				info.word = "answer question"
			}
			stateLeast = max(stateLeast, lipgloss.Width(info.word))
		case stateFailed:
			if _, retry := m.failedRequest(worker); retry {
				info.word = "failed · retry"
				stateLeast = max(stateLeast, lipgloss.Width(info.word))
			}
		}
		infos[index] = info
		stateLeast = max(stateLeast, lipgloss.Width(info.warning))
		if info.completedAfterFailure && !m.isNarrow() {
			stateLeast = max(stateLeast, lipgloss.Width(info.word))
		}
		olderFailures = olderFailures || info.olderUnreadFailures > 0
	}

	selectedRow := m.selectedTableRow()
	column := func(c tableColumn, text func(core.Worker, cardInfo) string, style func(int, string) string) tableColumn {
		for index, worker := range workers {
			c.cells = append(c.cells, text(worker, infos[index]))
		}
		for _, agent := range agents {
			c.cells = append(c.cells, m.subagentCell(c.title, agent))
		}

		title := c.title
		c.style = func(row int, text string) string {
			if row >= len(workers) {
				return m.subagentCellStyle(title, agents[row-len(workers)], text, row == selectedRow)
			}

			return style(row, text)
		}

		return c
	}
	muted := func(_ int, text string) string { return s.muted.Render(text) }
	orDash := func(text string) string {
		if text == "" {
			return "—"
		}

		return text
	}
	stateStyle := func(row int, text string) string {
		return lipgloss.NewStyle().Foreground(infos[row].color(s)).Render(text)
	}

	// The names of the subagents depend on the room, and on each other.
	labelled := make(map[int][]string)
	labels := func(width int) []string {
		if labelled[width] == nil {
			labelled[width] = subagentLabels(agents, width)
		}

		return labelled[width]
	}
	name := column(tableColumn{title: "NAME", least: 16, yields: 5, stays: true, refits: true, shorten: func(row, width int) string {
		if row < len(workers) {
			return fitWorkerName(workers[row].DisplayName(), width)
		}
		return labels(width)[row-len(workers)]
	}}, func(worker core.Worker, _ cardInfo) string { return oneLine(worker.DisplayName()) },
		func(row int, text string) string {
			if row == selectedRow {
				return s.bold.Render(text)
			}

			return s.text.Render(text)
		})
	copy(name.cells[len(workers):], labels(m.subagentNameCells()))
	for _, label := range labels(math.MaxInt32) {
		name.wanted = max(name.wanted, lipgloss.Width(label))
	}

	columns := []tableColumn{
		column(tableColumn{least: 1, stays: true}, func(_ core.Worker, info cardInfo) string { return info.state.glyph() }, stateStyle),
		name,
		column(tableColumn{title: "STATE", least: stateLeast, yields: 4, stays: true}, func(_ core.Worker, info cardInfo) string { return info.word }, stateStyle),
	}

	if olderFailures {
		columns = append(columns, column(tableColumn{title: "UNREAD", stays: true},
			func(_ core.Worker, info cardInfo) string { return info.olderFailuresText() },
			func(_ int, text string) string { return s.warning.Render(text) }))
	}

	// The cells of a hidden column are never built.
	build := map[string]func() tableColumn{
		"time": func() tableColumn {
			return column(tableColumn{title: "TIME", least: 1, stays: true}, func(worker core.Worker, info cardInfo) string {
				// A worker that finished keeps the duration of its last request.
				if info.elapsed == "" {
					return orDash(m.lastRequestDuration(worker))
				}

				return info.elapsed
			}, muted)
		},
		"changes": func() tableColumn {
			return column(tableColumn{title: "CHANGES", least: 1, dropOrder: 6}, func(_ core.Worker, info cardInfo) string { return orDash(info.changesText()) },
				func(row int, text string) string {
					if !infos[row].counts.known {
						return s.muted.Render(text)
					}

					return s.styledChanges(infos[row].counts, lipgloss.NewStyle())
				})
		},
		"model": func() tableColumn {
			c := tableColumn{title: "MODEL", least: 12, yields: 3, dropOrder: 5}
			c.shorten = func(row, width int) string { return fitModelSettings(workers[row], width) }
			return column(c, func(worker core.Worker, _ cardInfo) string { return shortModelSettings(worker) }, muted)
		},
		"role": func() tableColumn {
			return column(tableColumn{title: "ROLE", least: 10, yields: 2, dropOrder: 4}, func(worker core.Worker, _ cardInfo) string { return orDash(workerRoleCell(worker)) }, muted)
		},
		"runtime": func() tableColumn {
			return column(tableColumn{title: "RUNTIME", least: 7, yields: 1, dropOrder: 3}, func(worker core.Worker, _ cardInfo) string { return orDash(worker.Runtime.Label()) }, muted)
		},
		"branch": func() tableColumn {
			return column(tableColumn{title: "BRANCH", least: 10, fromFront: true, dropOrder: 1}, func(_ core.Worker, info cardInfo) string { return orDash(shortBranch(info.branch, 1<<10)) },
				func(_ int, text string) string { return s.text.Render(text) })
		},
		"context": func() tableColumn {
			return column(tableColumn{title: "CONTEXT", least: 1, dropOrder: 2}, func(worker core.Worker, _ cardInfo) string { return orDash(m.contextCell(worker)) },
				func(row int, text string) string {
					if _, warned := m.contextMeter(workers[row]); warned {
						return s.warning.Render(text)
					}

					return s.muted.Render(text)
				})
		},
	}

	contextReported := m.anyContextReported()
	for _, entry := range optionalColumns {
		if m.columnHidden(entry.id) || (entry.id == "context" && !contextReported) {
			continue
		}

		next := build[entry.id]()
		if m.isNarrow() && !next.stays {
			continue
		}
		columns = append(columns, next)
	}

	return columns
}

// workerRoleCell is "reviewer · <role>", the kind alone when the worker has no
// role, or the role alone.
func workerRoleCell(worker core.Worker) string {
	kind, role := oneLine(worker.Kind), oneLine(worker.Role)
	switch {
	case kind != "" && role != "":
		return kind + partSeparator + role
	case kind != "":
		return kind
	default:
		return role
	}
}

// lastRequestDuration is how long the worker's latest finished request ran, or
// "" when none did.
func (m model) lastRequestDuration(worker core.Worker) string {
	for _, id := range slices.Backward(worker.RequestIDs) {
		request := m.data.Requests[id]
		if !request.StartedAt.IsZero() && !request.FinishedAt.IsZero() {
			return formatElapsed(request.FinishedAt.Sub(request.StartedAt))
		}
	}

	return ""
}

func (m model) contextCell(worker core.Worker) string {
	percent, warned := m.contextMeter(worker)
	if percent == nil {
		return ""
	}

	label := contextPercentLabel(*percent)
	if warned {
		return "! " + label
	}

	return label
}

// stableColumns is how many columns at the front never leave: the glyph, the
// name and the state.
const stableColumns = 3

// fitColumns sizes the columns to their content within width. When the table
// is too wide, BRANCH and then CONTEXT leave first, before any other column
// is squeezed. Then the columns that yield give up room, down to their least
// width, RUNTIME first and the name last. A column that still does not fit at
// its least width leaves in the order of its dropOrder (RUNTIME, ROLE, MODEL,
// CHANGES); one without a dropOrder leaves from the end. So a name is never
// cut while another column could give room. Room that is left over goes to a
// column that wants more than its cells.
func fitColumns(columns []tableColumn, width int) []tableColumn {
	columns = slices.Clone(columns)
	for index := range columns {
		columns[index].width = columns[index].natural()
	}

	// A column that never yields keeps its natural width.
	floor := func(c tableColumn) int {
		if c.yields == 0 {
			return c.natural()
		}

		return min(c.least, c.natural())
	}
	sum := func(widthOf func(tableColumn) int) int {
		total := tableMarker
		for index, c := range columns {
			if index > 0 {
				total += tableGap
			}
			total += widthOf(c)
		}

		return total
	}
	total := func() int { return sum(func(c tableColumn) int { return c.width }) }

	// leaver is the column to leave next, or -1. Only a column with a
	// dropOrder up to maxOrder is a candidate, the lowest order first.
	leaver := func(maxRank int) int {
		best := -1
		for index := len(columns) - 1; index >= stableColumns; index-- {
			c := columns[index]
			if c.stays || leaveRank(c) > maxRank {
				continue
			}
			if best < 0 || leaveRank(c) < leaveRank(columns[best]) {
				best = index
			}
		}

		return best
	}
	leave := func(index int) { columns = slices.Delete(columns, index, index+1) }

	for total() > width {
		index := leaver(earlyDrops)
		if index < 0 {
			break
		}
		leave(index)
	}
	for sum(floor) > width {
		index := leaver(unordered)
		if index < 0 {
			break
		}
		leave(index)
	}

	squeezed := make([]int, 0, len(columns))
	for index, c := range columns {
		if c.yields > 0 {
			squeezed = append(squeezed, index)
		}
	}
	slices.SortStableFunc(squeezed, func(a, b int) int { return columns[a].yields - columns[b].yields })

	for _, index := range squeezed {
		if excess := total() - width; excess > 0 {
			columns[index].width = max(floor(columns[index]), columns[index].width-excess)
		}
	}
	if excess := total() - width; excess > 0 && len(columns) > 1 {
		columns[1].width = max(1, columns[1].width-excess)
	}
	for index, c := range columns {
		if spare := width - total(); spare > 0 && c.wanted > c.width {
			columns[index].width = min(c.wanted, c.width+spare)
		}
	}

	return columns
}

const (
	// earlyDrops is the highest dropOrder that leaves before any column is
	// squeezed: BRANCH, then CONTEXT.
	earlyDrops = 2
	// unordered is the rank of a column without a dropOrder: it leaves after
	// all that have one, and from the end.
	unordered = 1 << 10
)

// leaveRank ranks a column for leaving: its dropOrder, or unordered.
func leaveRank(c tableColumn) int {
	if c.dropOrder == 0 {
		return unordered
	}

	return c.dropOrder
}

// tableMarker is the room for the "▌" that marks the selected row.
const tableMarker = 2

// tableTitle is "WORKERS · all 21" or "WORKERS · active & unread 3", and the
// key that switches between them. A click on it switches too. The count is
// the workers the filter lets through; "+ selected" marks the extra row of a
// selected worker the filter keeps although it needs nothing.
func (m model) tableTitle(width int) string {
	s := m.theme()
	filter := "all " + strconv.Itoa(m.inboxMatches())
	if m.inboxNeedsReading {
		filter = "active & unread " + strconv.Itoa(m.inboxMatches())
		if m.hasSelectedWorker() && !m.needsReading(m.data.Workers[m.selected]) {
			filter += " + selected"
		}
	}

	// The name of the selected tab comes first. The key hint shows whole or not
	// at all, and an active filter cuts the name to keep its count in view.
	rest := " WORKERS · " + filter
	name := m.currentTabLabel("", "")
	label := m.currentTabLabel(" ", " ·")
	if m.inboxNeedsReading && name != "" {
		room := width - lipgloss.Width(rest) - lipgloss.Width("  ·")
		label = " " + ansi.Truncate(name, max(1, room), "…") + " ·"
	}

	title := s.muted.Bold(true).Render(label + rest)
	hint := s.muted.Render(" · " + m.keys.ctrl("F"))
	if lipgloss.Width(title+hint) <= width {
		title += hint
	}

	return fit(title, width)
}

// inboxLine is one line of the table below its headings: the row of an item,
// or the heading that precedes the Claude subagents of a conversation, which
// belongs to no item.
type inboxLine struct {
	item    workerListItem
	heading string
}

// inboxLayout turns the items into the table's lines. The subagents of
// each conversation get a heading, as in the main list.
func (m model) inboxLayout(items []workerListItem) []inboxLine {
	lines := make([]inboxLine, 0, len(items)+1)
	for index, item := range items {
		if m.startsConversation(items, index) {
			lines = append(lines, inboxLine{heading: subagentHeading(m.claudeSubagents()[item.index])})
		}

		lines = append(lines, inboxLine{item: item})
	}

	return lines
}

// addWorkerTable adds the workers of the filter as a table within height
// rows: a title, the column headings and the lines of the main list's view,
// section headers with their workers and the Claude subagents below, as many
// as fit, keeping the selected one in view.
func (m model) addWorkerTable(view *inboxView, layout []inboxLine, width, height int) {
	s := m.theme()
	view.filterLine = len(view.lines)
	view.add(m.tableTitle(width))
	if len(layout) == 0 {
		for _, line := range m.emptyListLines(width - 1) {
			view.add(" " + line)
		}
		return
	}

	columns := fitColumns(m.workerColumns(), width)
	headings := make([]string, len(columns))
	for index, c := range columns {
		headings[index] = fit(c.title, c.width)
	}
	view.add(fit(s.muted.Render(strings.Repeat(" ", tableMarker)+strings.Join(headings, strings.Repeat(" ", tableGap))), width))

	selection := m.currentListSelection()
	selected := slices.IndexFunc(layout, func(line inboxLine) bool { return line.heading == "" && line.item.selection == selection })
	room := min(max(1, height-2), len(layout))
	start := 0
	if selected >= 0 {
		start = min(max(0, selected-room+1), len(layout)-room)
	}
	shown := slices.Clone(layout[start : start+room])
	// A scrolled table ends with the selected row. When it starts amid the
	// subagents of a conversation, their heading takes the place of the first.
	if first := shown[0]; room > 1 && start > 0 && first.heading == "" && first.item.selection.kind == subagentRow {
		shown[0] = inboxLine{heading: subagentHeading(m.claudeSubagents()[first.item.index])}
	}
	for _, line := range shown {
		switch {
		case line.heading != "":
			view.add(fit(s.bold.Render(line.heading), width))
		case line.item.selection.kind == sectionRow:
			view.rows[len(view.lines)] = line.item
			view.add(fit(m.sectionHeading(*line.item.section, width), width))
		default:
			marker := strings.Repeat(" ", tableMarker)
			if line.item.selection == selection {
				marker = s.active.Render("▌") + " "
			}

			row := m.tableRow(line.item)
			cells := make([]string, len(columns))
			for index, c := range columns {
				cells[index] = c.cell(row)
			}
			view.rows[len(view.lines)] = line.item
			view.add(fit(marker+strings.Join(cells, strings.Repeat(" ", tableGap)), width))
		}
	}
}
