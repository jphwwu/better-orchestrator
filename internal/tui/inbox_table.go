package tui

import (
	"slices"
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

const (
	// wideInbox is the width from which the table adds role, runtime and
	// context usage.
	wideInbox = 120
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
	cells     []string
	style     func(row int, text string) string
	width     int
}

// minBranchColumn is the least width of the BRANCH column.
const minBranchColumn = 4

func (c tableColumn) natural() int {
	width := lipgloss.Width(c.title)
	for _, cell := range c.cells {
		width = max(width, lipgloss.Width(cell))
	}

	return width
}

func (c tableColumn) cell(row int) string {
	text := c.cells[row]
	if lipgloss.Width(text) > c.width {
		if c.fromFront {
			text = ansi.TruncateLeft(text, lipgloss.Width(text)-max(0, c.width-1), "…")
		} else {
			text = ansi.Truncate(text, c.width, "…")
		}
	}

	return fit(c.style(row, text), c.width)
}

// workerColumns are the columns for the width, in the order they show. Below
// 65 columns only the glyph, name, state and time remain.
func (m model) workerColumns(width int) []tableColumn {
	s := m.theme()
	workers := m.data.Workers
	infos := make([]cardInfo, len(workers))
	for index, worker := range workers {
		infos[index] = m.cardInfo(worker)
	}

	column := func(title string, least, yields int, text func(core.Worker, cardInfo) string, style func(int, string) string) tableColumn {
		c := tableColumn{title: title, least: least, yields: yields, style: style}
		for index, worker := range workers {
			c.cells = append(c.cells, text(worker, infos[index]))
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

	columns := []tableColumn{
		column("", 1, 0, func(_ core.Worker, info cardInfo) string { return info.state.glyph() },
			func(row int, text string) string {
				return lipgloss.NewStyle().Foreground(infos[row].state.color(s)).Render(text)
			}),
		column("NAME", 6, 6, func(worker core.Worker, _ cardInfo) string { return oneLine(worker.DisplayName()) },
			func(row int, text string) string {
				if m.hasSelectedWorker() && row == m.selected {
					return s.bold.Render(text)
				}

				return s.text.Render(text)
			}),
		column("STATE", 7, 5, func(_ core.Worker, info cardInfo) string { return info.word },
			func(row int, text string) string {
				return lipgloss.NewStyle().Foreground(infos[row].state.color(s)).Render(text)
			}),
		column("TIME", 1, 0, func(_ core.Worker, info cardInfo) string { return orDash(info.elapsed) }, muted),
	}
	if m.isNarrow() {
		return columns
	}

	branch := column("BRANCH", minBranchColumn, 2, func(_ core.Worker, info cardInfo) string { return orDash(shortBranch(info.branch, 1<<10)) },
		func(_ int, text string) string { return s.text.Render(text) })
	branch.fromFront = true
	columns = append(columns,
		branch,
		column("CHANGES", 1, 0, func(_ core.Worker, info cardInfo) string { return orDash(info.changesText()) },
			func(row int, text string) string {
				if !infos[row].counts.known {
					return s.muted.Render(text)
				}

				return s.styledChanges(infos[row].counts, lipgloss.NewStyle())
			}),
		column("MODEL", 4, 1, func(worker core.Worker, _ cardInfo) string { return shortModelSettings(worker) }, muted),
	)
	if width < wideInbox {
		return columns
	}

	return append(columns,
		column("ROLE", 4, 3, func(worker core.Worker, _ cardInfo) string { return orDash(oneLine(worker.Role)) }, muted),
		column("RUNTIME", 4, 3, func(worker core.Worker, _ cardInfo) string { return orDash(runtimeName(worker)) }, muted),
		column("CONTEXT", 1, 0, func(worker core.Worker, _ cardInfo) string { return orDash(m.contextCell(worker)) },
			func(row int, text string) string {
				if _, warned := m.contextMeter(workers[row]); warned {
					return s.warning.Render(text)
				}

				return s.muted.Render(text)
			}),
	)
}

// runtimeName is the worker's runtime, or its kind when it has one.
func runtimeName(worker core.Worker) string {
	if kind := oneLine(worker.Kind); kind != "" {
		return kind
	}

	return worker.Runtime.Label()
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

// fitColumns sizes the columns to their content within width. When the table
// is too wide, the columns that yield give up room first, down to their
// least width, and the name only after all of them; a column that still does
// not fit is left out from the end. So a name is never cut while another
// column could give room.
func fitColumns(columns []tableColumn, width int) []tableColumn {
	columns = slices.Clone(columns)
	for index := range columns {
		columns[index].width = columns[index].natural()
	}

	total := func() int {
		sum := tableMarker
		for index, c := range columns {
			if index > 0 {
				sum += tableGap
			}
			sum += c.width
		}

		return sum
	}

	order := make([]int, 0, len(columns))
	for index, c := range columns {
		if c.yields > 0 {
			order = append(order, index)
		}
	}
	slices.SortStableFunc(order, func(a, b int) int { return columns[a].yields - columns[b].yields })

	for _, index := range order {
		if excess := total() - width; excess > 0 {
			columns[index].width = max(columns[index].least, columns[index].width-excess)
		}
	}

	// The glyph, name, state and time stay; the rest leave from the end.
	for len(columns) > 4 && total() > width {
		columns = columns[:len(columns)-1]
	}
	if excess := total() - width; excess > 0 {
		columns[1].width = max(1, columns[1].width-excess)
	}

	return columns
}

// tableMarker is the room for the "▌" that marks the selected row.
const tableMarker = 2

// tableTitle is "WORKERS · all 21" or "WORKERS · needs reading 3", and the
// key that switches between them. A click on it switches too. The count is
// the workers the filter lets through; "+ selected" marks the extra row of a
// selected worker the filter keeps although it needs nothing.
func (m model) tableTitle(width int) string {
	s := m.theme()
	filter := "all " + strconv.Itoa(m.inboxMatches())
	if m.inboxNeedsReading {
		filter = "needs reading " + strconv.Itoa(m.inboxMatches())
		if m.hasSelectedWorker() && !m.needsReading(m.data.Workers[m.selected]) {
			filter += " + selected"
		}
	}

	// The name of the selected tab comes first, so that only the width of the
	// terminal can cut it.
	title := s.muted.Bold(true).Render(m.currentTabLabel(" ", " ·")+" WORKERS · "+filter) +
		s.muted.Render(" · "+m.keys.ctrl("F"))
	return fit(title, width)
}

// addWorkerTable adds the workers of the filter as a table within height
// rows: a title, the column headings and one row per worker, as many as fit,
// keeping the selected one in view.
func (m model) addWorkerTable(view *inboxView, width, height int) {
	s := m.theme()
	view.filterLine = len(view.lines)
	view.add(m.tableTitle(width))
	rows := m.inboxRows()
	if len(rows) == 0 {
		for _, line := range m.emptyListLines(width - 1) {
			view.add(" " + line)
		}
		return
	}

	columns := fitColumns(m.workerColumns(width), width)
	headings := make([]string, len(columns))
	for index, c := range columns {
		headings[index] = fit(c.title, c.width)
	}
	view.add(fit(s.muted.Render(strings.Repeat(" ", tableMarker)+strings.Join(headings, strings.Repeat(" ", tableGap))), width))

	room := min(max(1, height-2), len(rows))
	start := 0
	if position := slices.Index(rows, m.selected); m.hasSelectedWorker() && position >= 0 {
		start = min(max(0, position-room+1), len(rows)-room)
	}
	for _, row := range rows[start : start+room] {
		marker := strings.Repeat(" ", tableMarker)
		if m.hasSelectedWorker() && row == m.selected {
			marker = s.active.Render("▌") + " "
		}

		cells := make([]string, len(columns))
		for index, c := range columns {
			cells[index] = c.cell(row)
		}
		view.rows[len(view.lines)] = row
		view.add(fit(marker+strings.Join(cells, strings.Repeat(" ", tableGap)), width))
	}
}
