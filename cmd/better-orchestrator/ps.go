package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/tui"
)

const (
	// psWidth is the width the worker table fits.
	psWidth = 100
	// psGap is the space between two columns.
	psGap = 2
	// shortIDCells is the length of the short worker ID.
	shortIDCells = 8
	// The other columns and their gaps normally need at least 65 cells.
	// A full warning with a prior interruption can take two more cells.
	usualStateWidth = psWidth - 65
	usualStateLimit = usualStateWidth + 2
)

// workerRow is one worker's cells in the worker table.
type workerRow struct {
	id, name, runtime, model, repository, state, elapsed, needs string
	olderFailures                                               string
	stateMinimum                                                int
	color                                                       lipgloss.TerminalColor
}

// runPS prints one line per worker of the shared service and of every running
// session. It reads the sessions' TUI sockets and nothing else: it starts no
// service, sends only inspection requests, and prints no conversation, owner
// or session ID, so it gives a coordinating agent no way to address another
// session's workers.
func runPS(ctx context.Context, args []string, out io.Writer, now func() time.Time) error {
	flags, repository, filter := psFlags()
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return commandUsageError("ps")
	}

	var scope *local.RepositoryScope
	if *repository != "" {
		resolved, err := local.ResolveRepositoryScope(*repository)
		if err != nil {
			return fmt.Errorf("--repo %s: not a Git repository: %w", *repository, err)
		}
		scope = &resolved
	}

	if filter.mine {
		if filter.ownerID = local.CurrentConversationID(); filter.ownerID == "" {
			return errors.New("--mine needs a recognized coordinating-agent conversation; none was found in the environment")
		}
	}

	filter.runLabel = strings.Join(strings.Fields(filter.runLabel), " ")
	report, err := readPSReport(ctx, scope, *filter, now())
	if err != nil {
		return err
	}
	if report.received > 0 || len(report.missing) == 0 {
		report.print(out, scope, *filter)
	}
	if n := len(report.missing); n > 0 {
		slices.Sort(report.missing)
		return fmt.Errorf("ps: incomplete results (%d unavailable, %d received: %s). Retry ps or run doctor --offline", n, report.received, strings.Join(slices.Compact(report.missing), ", "))
	}
	return nil
}

func (r psReport) print(out io.Writer, scope *local.RepositoryScope, filter psFilter) {
	switch {
	case r.received == 0:
		fmt.Fprintln(out, "No Better Orchestrator service is running.")
		return
	case len(r.rows) > 0:
		renderWorkerTable(out, r.rows, isTerminal(out))
		fmt.Fprintln(out, "Full IDs for shared workers: better-orchestrator list")
	case r.closed > 0:
		// The footer describes a run with no open workers.
	case len(r.missing) > 0:
		fmt.Fprintln(out, "No matching workers in the available snapshots.")
	case filter.mine || filter.runLabel != "":
		fmt.Fprintln(out, "No workers match the filter.")
	case scope != nil:
		fmt.Fprintln(out, "No workers in this repository.")
	default:
		fmt.Fprintln(out, "No workers are running.")
	}
	for _, run := range r.runs {
		scopeNote := ""
		if filter.mine || scope != nil {
			scopeNote = " (whole run across this service, including filtered workers)"
		}
		if len(r.missing) > 0 {
			scopeNote += " (partial report)"
		}
		fmt.Fprintf(out, "run %s: %s%s\n", run.label, run.cost, scopeNote)
	}
	if r.closed > 0 {
		noun := "workers"
		if r.closed == 1 {
			noun = "worker"
		}
		label := strings.ReplaceAll(tui.OneLine(filter.runLabel), "'", "'\\''")
		list := "list --closed"
		if !filter.mine {
			list += " --all"
		}
		fmt.Fprintf(out, "%d closed %s with this label; %s --run '%s'\n", r.closed, noun, list, label)
	}
	if r.hidden > 0 {
		noun := "workers"
		if r.hidden == 1 {
			noun = "worker"
		}
		fmt.Fprintf(out, "%d idle %s of earlier runs hidden; ps without --repo lists them\n", r.hidden, noun)
	}
}

// psFilter narrows the workers ps lists to a conversation and a run.
type psFilter struct {
	mine     bool
	ownerID  string
	runLabel string
}

func (f psFilter) keeps(worker core.Worker) bool {
	return (!f.mine || worker.OwnerID == f.ownerID) && (f.runLabel == "" || worker.RunLabel == f.runLabel)
}

func psFlags() (*flag.FlagSet, *string, *psFilter) {
	flags := flag.NewFlagSet("ps", flag.ContinueOnError)
	repository := flags.String("repo", os.Getenv("BETTER_ORCHESTRATOR_REPO"), "show only the workers of this Git repository")
	filter := &psFilter{}
	flags.BoolVar(&filter.mine, "mine", false, "show only the workers of this conversation; needs a recognized conversation and hides private-session workers")
	flags.StringVar(&filter.runLabel, "run", "", "show only the workers of this run label")
	return flags, repository, filter
}

// runCost is the footer of one run label under the table: the sum of the
// run's requests.
type runCost struct{ label, cost string }

// psReport holds table rows, run costs and counts from the selected sessions.
type psReport struct {
	rows     []workerRow
	runs     []runCost
	received int
	missing  []string
	hidden   int
	closed   int
}

// readPSReport reads every running session's overview and builds the worker
// table and run summaries.
func readPSReport(ctx context.Context, scope *local.RepositoryScope, filter psFilter, now time.Time) (psReport, error) {
	ctx, cancel := context.WithTimeout(ctx, psFetchBudget)
	defer cancel()

	sessions, rejected, err := local.SessionsForReport()
	if err != nil {
		if len(sessions) == 0 {
			return psReport{}, errors.New("ps: session discovery failed. Check state directory access")
		}
		rejected++
	}

	var report psReport
	for range rejected {
		report.missing = append(report.missing, "check ownership and permissions (directories 0700, sockets 0600)")
	}
	snapshots := readPSSnapshots(ctx, sessions, filter.runLabel)
	for index := range sessions {
		result, ok := snapshots[index]
		if !ok {
			report.missing = append(report.missing, snapshotFailure(ctx.Err()))
			continue
		}
		if result.err != nil {
			report.missing = append(report.missing, snapshotFailure(result.err))
			continue
		}
		report.addSnapshot(result.data, scope, filter, now)
	}

	return report, nil
}

// Use fixed categories. A raw error can include the private session socket
// path or text from a service response.
func snapshotFailure(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused, service stopped or stale socket"
	case errors.Is(err, os.ErrPermission):
		return "permission denied"
	default:
		return "connection or response error"
	}
}

func (r *psReport) addSnapshot(snapshot core.Snapshot, scope *local.RepositoryScope, filter psFilter, now time.Time) {
	r.received++

	// Only the workers the filter keeps count as hidden.
	filtered := snapshot
	filtered.Workers = slices.DeleteFunc(slices.Clone(snapshot.Workers), func(worker core.Worker) bool { return !filter.keeps(worker) })
	workers, leftOut := tui.ScopedWorkers(filtered, scope, now)
	r.hidden += leftOut
	foreignLabels := map[string]bool{}
	if filter.mine && len(snapshot.RunCosts) > 0 {
		for _, workers := range [][]core.Worker{snapshot.Workers, snapshot.ClosedWorkers} {
			for _, w := range workers {
				if w.OwnerID != filter.ownerID {
					foreignLabels[w.RunLabel] = true
				}
			}
		}
	}
	seen := map[string]bool{}
	addRun := func(w core.Worker, label string) {
		if label == "" {
			return
		}
		key, name, summary := "label:"+label, tui.OneLine(label), "not reported"
		if w.RunCostGroup != "" {
			key = "group:" + w.RunCostGroup
			if report := snapshot.RunCostReports[w.RunCostGroup]; report.Full.Summary != "" {
				summary = report.Full.Summary
				if _, unique := snapshot.RunCosts[label]; !unique {
					name += " · " + tui.OneLine(w.RunCostGroup[:min(8, len(w.RunCostGroup))])
				}
			}
		} else if sum := snapshot.RunCosts[label]; sum.Summary != "" {
			// An unfiltered legacy snapshot omits archived members of the total.
			if filter.mine && (filter.runLabel == "" || foreignLabels[label]) {
				summary = "not attributable to this conversation"
			} else {
				summary = sum.Summary
			}
		}
		if !seen[key] {
			seen[key] = true
			r.runs = append(r.runs, runCost{label: name, cost: summary})
		}
	}
	for _, worker := range workers {
		r.rows = append(r.rows, workerRowFor(snapshot, worker, now))
		addRun(worker, worker.RunLabel)
	}
	if filter.runLabel == "" {
		return
	}
	for _, worker := range snapshot.ClosedWorkers {
		if filter.keeps(worker) && (scope == nil || scope.Contains(worker)) {
			r.closed++
			addRun(worker, filter.runLabel)
		}
	}
}

// workerRowFor is the row of one worker of a session's snapshot.
func workerRowFor(data core.Snapshot, worker core.Worker, now time.Time) workerRow {
	summary := tui.SummarizeWorker(data, worker, now)
	repository := ""
	if worker.Repository != "" {
		repository = tui.OneLine(filepath.Base(worker.Repository))
	}

	state := summary.Glyph + " " + summary.Word
	stateMinimum := 0
	if summary.CompactOutcome != "" {
		stateMinimum = lipgloss.Width(state)
	}
	if summary.RequestNote != "" {
		state += " · " + summary.RequestNote
		if lipgloss.Width(state) > usualStateLimit {
			// The glyph still carries readiness and the unread marker. Keep
			// the outcome or decision and the complete request note.
			word, _, _ := strings.Cut(summary.Word, " · ")
			if summary.CompactOutcome != "" {
				word = summary.CompactOutcome
			}
			state = summary.Glyph + " " + strings.TrimPrefix(word, "awaiting ") + " · " + summary.RequestNote
		}
		stateMinimum = lipgloss.Width(state)
	}
	if summary.Silence != "" {
		state += " · silent " + summary.Silence
	}
	if slot := worker.HeavySlot; slot != nil && slot.Waiting {
		state += fmt.Sprintf(" · slot wait (%d running)", slot.Running)
	}
	if cost := worker.LatestRequestCost; cost != nil && cost.Credits != nil {
		state += " · " + cost.Credits.Summary()
	}
	olderFailures := ""
	if summary.OlderUnreadFailures > 0 {
		olderFailures = "✕" + strconv.Itoa(summary.OlderUnreadFailures)
	}

	return workerRow{
		id:            orDash(shortWorkerID(worker.ID)),
		name:          tui.OneLine(worker.DisplayName()),
		runtime:       summary.Runtime,
		model:         modelCell(summary.Model),
		repository:    orDash(repository),
		state:         state,
		stateMinimum:  stateMinimum,
		olderFailures: olderFailures,
		elapsed:       orDash(summary.Elapsed),
		needs:         orDash(summary.Needs),
		color:         summary.Color,
	}
}

// shortWorkerID is the worker ID without its "worker_" prefix, cut to its
// first shortIDCells characters. The table never cuts it further; `list`
// prints the whole ID.
func shortWorkerID(id string) string {
	runes := []rune(strings.TrimPrefix(id, "worker_"))
	return string(runes[:min(len(runes), shortIDCells)])
}

// modelCell is the worker's model, or the word for the runtime's default.
func modelCell(model string) string {
	if model = tui.OneLine(model); model == "" {
		return "default"
	}

	return model
}

// orDash is the text of a cell that has nothing to show.
func orDash(text string) string {
	if text == "" {
		return "—"
	}

	return text
}

// isTerminal reports whether out is a terminal, the only case that gets colors.
func isTerminal(out io.Writer) bool {
	file, ok := out.(*os.File)
	if !ok {
		return false
	}
	info, err := file.Stat()

	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// psColumn is one column of the worker table. Its cells are plain text that
// the column cuts to its width.
type psColumn struct {
	title string
	// least is the narrowest the column gets before it stops giving room.
	least int
	// compactLeast leaves extra room when the request information needs it.
	compactLeast int
	// yields orders the columns that give up room when the table is too wide,
	// lowest first; zero never shrinks.
	yields int
	// colored marks the columns that take the color of the worker's state.
	colored bool
	cells   []string
	width   int
}

func (c psColumn) natural() int {
	width := lipgloss.Width(c.title)
	for _, cell := range c.cells {
		width = max(width, lipgloss.Width(cell))
	}

	return width
}

// psColumns are the columns of the table, in the order they show: the short
// worker ID, the name, the runtime and the model, the repository, the state
// with its glyph, how long the active request has run, and what waits for the
// user. OLD shows an unread failure count when at least one row has one.
func psColumns(rows []workerRow) []psColumn {
	// Keep the request outcome ahead of optional silence, slot and cost
	// details.
	stateMinimum := 11
	olderFailures := false
	for _, row := range rows {
		stateMinimum = max(stateMinimum, row.stateMinimum)
		olderFailures = olderFailures || row.olderFailures != ""
	}
	modelMinimum := 10 - min(2, max(0, stateMinimum-usualStateWidth))
	column := func(title string, least, compactLeast, yields int, colored bool, cell func(workerRow) string) psColumn {
		c := psColumn{title: title, least: least, compactLeast: compactLeast, yields: yields, colored: colored}
		for _, row := range rows {
			c.cells = append(c.cells, cell(row))
		}

		return c
	}

	columns := []psColumn{
		column("SHORT ID", shortIDCells, 0, 0, false, func(row workerRow) string { return row.id }),
		column("NAME", 8, 4, 1, false, func(row workerRow) string { return row.name }),
		column("RUNTIME", 4, 3, 4, false, func(row workerRow) string { return row.runtime }),
		column("MODEL", modelMinimum, 3, 3, false, func(row workerRow) string { return row.model }),
		column("REPOSITORY", 10, 3, 2, false, func(row workerRow) string { return row.repository }),
		column("STATE", stateMinimum, 0, 5, true, func(row workerRow) string { return row.state }),
		column("TIME", 7, 4, 6, false, func(row workerRow) string { return row.elapsed }),
		column("NEEDS", 0, 0, 0, true, func(row workerRow) string { return row.needs }),
	}
	if olderFailures {
		columns = append(columns, column("OLD", 0, 0, 0, false, func(row workerRow) string { return orDash(row.olderFailures) }))
	}
	return columns
}

// fitPSColumns sizes the columns to their content within psWidth. The columns
// that yield give up room in order, down to their least width: the name first,
// then the repository, the model, the runtime, optional state notes and the
// elapsed time. With long request information the identity columns and time
// can give up more space. The short ID and attention markers stay full width.
func fitPSColumns(columns []psColumn) []psColumn {
	columns = slices.Clone(columns)
	for index := range columns {
		columns[index].width = columns[index].natural()
	}

	total := func() int {
		sum := 0
		for index, c := range columns {
			if index > 0 {
				sum += psGap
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

	// A large OLD count can need more than the three cells of its
	// heading. Only then let compact columns shrink to one character
	// plus an ellipsis. Never widen a naturally short column.
	for pass := range 3 {
		for _, index := range order {
			excess := total() - psWidth
			if excess <= 0 {
				return columns
			}
			c := &columns[index]
			floor := c.least
			if pass > 0 {
				if c.compactLeast == 0 {
					continue
				}
				floor = c.compactLeast
				if pass == 2 {
					floor = 2
				}
			}
			c.width -= min(excess, max(0, c.width-floor))
		}
	}

	return columns
}

// renderWorkerTable writes the workers as a table of aligned columns that fit
// psWidth: the headings and one line per worker. Only a colored table styles
// the state and the marker, in the color of the worker's state.
func renderWorkerTable(out io.Writer, rows []workerRow, colored bool) {
	columns := fitPSColumns(psColumns(rows))
	gap := strings.Repeat(" ", psGap)
	last := len(columns) - 1

	headings := make([]string, len(columns))
	for index, c := range columns {
		headings[index] = fitCell(c.title, c.width, index != last)
	}
	fmt.Fprintln(out, strings.Join(headings, gap))

	for rowIndex, row := range rows {
		style := lipgloss.NewStyle().Foreground(row.color)
		cells := make([]string, len(columns))
		for index, c := range columns {
			cell := fitCell(c.cells[rowIndex], c.width, index != last)
			if colored && c.colored {
				cell = style.Render(cell)
			}
			cells[index] = cell
		}
		fmt.Fprintln(out, strings.Join(cells, gap))
	}
}

// fitCell cuts text to width cells. Only a cell with a neighbor behind it is
// padded to the full width, so a line ends with its last cell.
func fitCell(text string, width int, pad bool) string {
	text = ansi.Truncate(text, width, "…")
	if gap := width - lipgloss.Width(text); pad && gap > 0 {
		text += strings.Repeat(" ", gap)
	}

	return text
}
