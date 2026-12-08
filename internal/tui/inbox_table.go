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
	cells []string
	style func(row int, text string) string
	width int
}

// minBranchColumn is the least width of the BRANCH column.
const minBranchColumn = 10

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

// optionalColumns are the columns F9 turns on and off, in the order they
// show. The glyph, NAME and STATE are always there. The id is what the
// settings file stores for a hidden column.
var optionalColumns = []struct{ id, title string }{
	{"time", "TIME"},
	{"changes", "CHANGES"},
	{"model", "MODEL"},
	{"role", "ROLE"},
	{"runtime", "RUNTIME"},
	{"branch", "BRANCH"},
	{"context", "CONTEXT"},
}

func isOptionalColumn(id string) bool {
	return slices.ContainsFunc(optionalColumns, func(column struct{ id, title string }) bool { return column.id == id })
}

// columnHidden is whether the user turned the optional column off in F9.
func (m model) columnHidden(id string) bool {
	return m.settings != nil && slices.Contains(strings.Split(m.settings.HiddenWorkerColumns, ","), id)
}

// anyContextReported is whether a listed worker reports its context usage.
// CONTEXT shows only then; today only Codex reports it.
func (m model) anyContextReported() bool {
	for _, row := range m.inboxRows() {
		if percent, _ := m.contextMeter(m.data.Workers[row]); percent != nil {
			return true
		}
	}

	return false
}

// workerColumns are the columns for the width, in the order they show:
// glyph, NAME, STATE, then the optional ones the user keeps. When the table
// is too wide, fitColumns drops them from the end, so BRANCH and CONTEXT go
// first. Below 65 columns only the glyph, name, state and time remain.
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

	glyph := column("", 1, 0, func(_ core.Worker, info cardInfo) string { return info.state.glyph() },
		func(row int, text string) string {
			return lipgloss.NewStyle().Foreground(infos[row].state.color(s)).Render(text)
		})
	name := column("NAME", 24, 6, func(worker core.Worker, _ cardInfo) string { return oneLine(worker.DisplayName()) },
		func(row int, text string) string {
			if m.hasSelectedWorker() && row == m.selected {
				return s.bold.Render(text)
			}

			return s.text.Render(text)
		})
	state := column("STATE", 7, 5, func(_ core.Worker, info cardInfo) string { return info.word },
		func(row int, text string) string {
			return lipgloss.NewStyle().Foreground(infos[row].state.color(s)).Render(text)
		})
	glyph.stays, name.stays, state.stays = true, true, true
	columns := []tableColumn{glyph, name, state}

	optional := map[string]tableColumn{
		"time": column("TIME", 1, 0, func(worker core.Worker, info cardInfo) string {
			// A worker that finished keeps the duration of its last request.
			if info.elapsed == "" {
				return orDash(m.lastRequestDuration(worker))
			}

			return info.elapsed
		}, muted),
		"changes": column("CHANGES", 1, 0, func(_ core.Worker, info cardInfo) string { return orDash(info.changesText()) },
			func(row int, text string) string {
				if !infos[row].counts.known {
					return s.muted.Render(text)
				}

				return s.styledChanges(infos[row].counts, lipgloss.NewStyle())
			}),
		"model": column("MODEL", 12, 1, func(worker core.Worker, _ cardInfo) string { return shortModelSettings(worker) }, muted),
		"role":  column("ROLE", 10, 3, func(worker core.Worker, _ cardInfo) string { return orDash(workerRoleCell(worker)) }, muted),
		"runtime": column("RUNTIME", 7, 3, func(worker core.Worker, _ cardInfo) string { return orDash(worker.Runtime.Label()) },
			muted),
		"branch": column("BRANCH", minBranchColumn, 2, func(_ core.Worker, info cardInfo) string { return orDash(shortBranch(info.branch, 1<<10)) },
			func(_ int, text string) string { return s.text.Render(text) }),
		"context": column("CONTEXT", 1, 0, func(worker core.Worker, _ cardInfo) string { return orDash(m.contextCell(worker)) },
			func(row int, text string) string {
				if _, warned := m.contextMeter(workers[row]); warned {
					return s.warning.Render(text)
				}

				return s.muted.Render(text)
			}),
	}
	optional["branch"] = withFromFront(optional["branch"])
	time := optional["time"]
	time.stays = true
	optional["time"] = time

	for _, entry := range optionalColumns {
		switch {
		case m.columnHidden(entry.id):
		case entry.id == "context" && !m.anyContextReported():
		case m.isNarrow() && !optional[entry.id].stays:
		default:
			columns = append(columns, optional[entry.id])
		}
	}

	return columns
}

func withFromFront(c tableColumn) tableColumn {
	c.fromFront = true
	return c
}

// workerRoleCell is "reviewer · <role>", the kind alone when the worker has no
// role, or the role alone.
func workerRoleCell(worker core.Worker) string {
	kind, role := oneLine(worker.Kind), oneLine(worker.Role)
	switch {
	case kind != "" && role != "":
		return kind + " · " + role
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

// fitColumns sizes the columns to their content within width. When the table
// is too wide, the columns that cannot fit even at their least width are
// left out from the end; then the columns that yield give up room, down to
// their least width, and the name only after all of them. So a name is never
// cut while another column could give room.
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

	// A column that never yields keeps its natural width.
	floor := func(c tableColumn) int {
		if c.yields == 0 {
			return c.natural()
		}

		return min(c.least, c.natural())
	}
	floors := func() int {
		sum := tableMarker
		for index, c := range columns {
			if index > 0 {
				sum += tableGap
			}
			sum += floor(c)
		}

		return sum
	}

	// The glyph, name, state and time stay; a column that does not fit even at
	// its least width leaves from the end, before any column is squeezed.
	for floors() > width {
		last := len(columns) - 1
		if columns[last].stays {
			break
		}
		columns = columns[:last]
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
			columns[index].width = max(floor(columns[index]), columns[index].width-excess)
		}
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
