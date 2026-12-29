package tui

import (
	"slices"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

type archiveView struct {
	workers  []local.ArchivedWorker
	selected int
	offset   int
	reading  bool
	loading  bool
	err      error
	load     uint64
}

type archiveLoaded struct {
	view    *archiveView
	load    uint64
	workers []local.ArchivedWorker
	err     error
}

func (m *model) openArchive() tea.Cmd {
	m.archive = &archiveView{loading: true}
	return m.refreshArchive()
}

func (m *model) refreshArchive() tea.Cmd {
	view := m.archive
	if view == nil {
		return nil
	}

	view.load++
	load := view.load
	return func() tea.Msg {
		workers, err := local.Archive()
		return archiveLoaded{view: view, load: load, workers: workers, err: err}
	}
}

// closedWorkersCounted carries how many closed workers the archive holds.
type closedWorkersCounted struct {
	generation uint64
	count      int
}

// countClosedWorkers counts the workers of the archive, so an empty worker list
// can say that closed workers are there. It leaves their conversations alone.
// A failed read leaves the count as it was.
func (m model) countClosedWorkers() tea.Cmd {
	return func() tea.Msg {
		workers, err := local.ArchivedWorkers()
		if err != nil && len(workers) == 0 {
			return nil
		}

		return closedWorkersCounted{generation: m.closedCount.generation, count: len(m.scopeArchive(workers))}
	}
}

// closedWorkerRecountInterval bounds how long the closed-worker count may lag
// behind an archive that changed while the live workers stayed the same.
const closedWorkerRecountInterval = 30 * time.Second

type closedWorkerCount struct {
	// Scope changes and newer archive reads supersede a count in flight.
	generation uint64
	at         time.Time
	// workers names the live workers of every session at that time.
	workers string
}

// recountClosedWorkers counts the archive again when the live workers changed,
// as a closed worker leaves them, or the last count is half a minute old, so
// discovery does not read the whole archive every second. It returns nil when
// no count is due.
func (m *model) recountClosedWorkers(tabs []sessionTab, now time.Time) tea.Cmd {
	var ids []string
	for _, tab := range tabs {
		for _, worker := range tab.snapshot().Workers {
			ids = append(ids, tab.info.ID+"/"+worker.ID)
		}
	}
	slices.Sort(ids)
	workers := strings.Join(ids, "\n")

	if !m.closedCount.at.IsZero() && workers == m.closedCount.workers && now.Sub(m.closedCount.at) < closedWorkerRecountInterval {
		return nil
	}

	m.closedCount = closedWorkerCount{generation: m.closedCount.generation + 1, at: now, workers: workers}
	return m.countClosedWorkers()
}

// emptyListText is what an empty worker list or Inbox table says: that
// nothing needs the user and where the closed workers went, or that no worker
// ever existed.
func (m model) emptyListText() string {
	if m.closedWorkers == 0 {
		return "No workers yet"
	}

	count := strconv.Itoa(m.closedWorkers) + " closed workers are"
	if m.closedWorkers == 1 {
		count = "1 closed worker is"
	}

	return "Nothing needs you. " + count + " in the archive (" + m.keys.ctrl("Y") + ")."
}

// emptyListLines is emptyListText wrapped at word boundaries to the width.
func (m model) emptyListLines(width int) []string {
	var lines []string
	for _, line := range strings.Split(ansi.Wrap(m.emptyListText(), max(1, width), ""), "\n") {
		lines = append(lines, m.theme().muted.Render(line))
	}

	return lines
}

func (m *model) finishArchiveLoad(msg archiveLoaded) {
	view := m.archive
	if view == nil || msg.view != view || msg.load != view.load {
		return
	}

	var selected local.ArchivedWorker
	if len(view.workers) > 0 {
		selected = view.workers[view.selected]
	}

	view.loading, view.err = false, msg.err
	view.workers = m.scopeArchive(msg.workers)
	if msg.err == nil {
		m.closedCount.generation++
		m.closedWorkers = len(view.workers)
	}
	for index, entry := range view.workers {
		if entry.Worker.ID == selected.Worker.ID && entry.Session.ID == selected.Session.ID {
			view.selected = index
			return
		}
	}

	view.selected = min(view.selected, max(0, len(view.workers)-1))
	view.reading, view.offset = false, 0
}

func (m model) archiveAction(action string) (tea.Model, tea.Cmd) {
	view := m.archive
	switch action {
	case "quit":
		return m, tea.Quit
	case "archive":
		m.archive = nil
	case "esc":
		if view.reading {
			view.reading = false
		} else {
			m.archive = nil
		}
	case "archive-open":
		if len(view.workers) > 0 {
			view.reading, view.offset = true, 0
		}
	case "cleanup":
		if m.canCleanArchivedWorktree() {
			entry := view.workers[view.selected]
			cmd := m.reviewCleanup(entry.CleanupClient(), entry.Worker.ID)
			return m, cmd
		}
	case "up", "down", "pgup", "pgdown":
		step := 1
		if action == "pgup" || action == "pgdown" {
			step = m.archiveHeight()
		}
		if action == "up" || action == "pgup" {
			step = -step
		}
		m.scrollArchive(step)
	case "toggle-raw":
		if view.reading && len(view.workers) > 0 {
			m.toggleRaw(view.workers[view.selected].Worker.ID)
		}
	case "group-prev", "group-next", "toggle-group":
		if view.reading {
			history := m.archivedHistoryModel()
			if action == "toggle-group" {
				history.toggleGroup()
			} else if action == "group-prev" {
				history.focusGroup(-1)
			} else {
				history.focusGroup(1)
			}

			lines := history.historyLines(m.archiveWidth())
			if lines.focused >= 0 {
				view.offset = min(lines.focused, max(0, len(lines.text)-m.archiveHeight()))
			}
		}
	default:
		if section, ok := sectionActions[action]; ok && view.reading {
			history := m.archivedHistoryModel()
			lines := history.historyLines(m.archiveWidth())
			key, row := history.toggleVisibleHistorySection(section, lines, m.archiveHistoryStart(len(lines.text)), m.archiveHeight())
			if key.request != "" {
				m.historySections = history.historySections
				m.keepArchiveSection(history, key, row)
			}
		}
	}

	return m, nil
}

func (m model) archiveTitle() string {
	if m.archive.reading {
		return "Archived conversation · " + m.archive.workers[m.archive.selected].Worker.DisplayName() + " · read only"
	}

	return "Worker archive"
}

func (m model) archiveBody() []string {
	view, s := m.archive, m.theme()
	if view.loading {
		return []string{s.muted.Render("Loading saved conversations…")}
	}
	if view.err != nil && len(view.workers) == 0 {
		return wrapStyled(clean(view.err.Error()), m.archiveWidth(), s.failure)
	}
	if len(view.workers) == 0 {
		return []string{s.muted.Render("No closed workers yet.")}
	}
	if view.reading {
		lines := m.archivedHistoryModel().historyLines(m.archiveWidth()).text
		start := m.archiveHistoryStart(len(lines))
		return append(m.archiveWarning(), lines[start:min(len(lines), start+m.archiveHeight())]...)
	}

	lines := m.archiveWarning()
	start := m.archiveListStart()
	for index := start; index < min(len(view.workers), start+m.archiveHeight()); index++ {
		entry := view.workers[index]
		marker, style := "  ", s.text
		if index == view.selected {
			marker, style = "› ", s.accent
		}
		lines = append(lines, style.Render(marker+clean(entry.Worker.DisplayName())+" · "+oneLine(entry.SessionLabel)))
	}
	return lines
}

func (m model) canCleanArchivedWorktree() bool {
	view := m.archive
	if view == nil || !view.reading || len(view.workers) == 0 {
		return false
	}

	worker := view.workers[view.selected].Worker
	return worker.Worktree != nil && !worker.WorktreeRemoved
}

func (m model) archiveWarning() []string {
	if m.archive.err == nil || len(m.archive.workers) == 0 {
		return nil
	}

	detail, _, _ := strings.Cut(m.archive.err.Error(), "\n")
	warning := "Archive warning · " + oneLine(strings.TrimSpace(detail))
	return wrapStyled(warning, m.archiveWidth(), m.theme().failure)[:1]
}

func (m model) archivedHistoryModel() model {
	entry := m.archive.workers[m.archive.selected]
	m.data = core.Snapshot{Workers: []core.Worker{entry.Worker}, Requests: entry.Requests, Thinking: entry.Thinking}
	m.selectionLost = false
	m.selected, m.selectedNative = 0, ""
	m.focusedSection = nil
	return m
}

func (m model) archiveWidth() int {
	return max(1, m.geometry().body.w-4)
}

func (m model) archiveHeight() int {
	return max(1, m.geometry().body.h-2-len(m.archiveWarning()))
}

func (m model) archiveListStart() int {
	return max(0, m.archive.selected-m.archiveHeight()+1)
}

func (m model) archiveHistoryStart(lineCount int) int {
	return min(m.archive.offset, max(0, lineCount-m.archiveHeight()))
}

func (m *model) scrollArchive(delta int) {
	view := m.archive
	if view.reading {
		lines := m.archivedHistoryModel().historyLines(m.archiveWidth())
		maxStart := max(0, len(lines.text)-m.archiveHeight())
		start := min(view.offset, maxStart)
		view.offset = min(max(start+delta, 0), maxStart)
	} else {
		view.selected = min(max(view.selected+delta, 0), max(0, len(view.workers)-1))
	}
}

func (m model) clickArchive(y int) (tea.Model, tea.Cmd) {
	view := m.archive
	row := y - m.geometry().body.y - 1 - len(m.archiveWarning())
	if row < 0 || row >= m.archiveHeight() {
		return m, nil
	}

	if !view.reading {
		index := m.archiveListStart() + row
		if index < len(view.workers) {
			view.selected, view.reading, view.offset = index, true, 0
		}
		return m, nil
	}

	history := m.archivedHistoryModel()
	lines := history.historyLines(m.archiveWidth())
	index := m.archiveHistoryStart(len(lines.text)) + row
	if index >= len(lines.targets) {
		return m, nil
	}
	target := lines.targets[index]
	switch {
	case target.sectionButton:
		history.toggleHistorySection(target.section, target.preview)
		m.historySections = history.historySections
		m.keepArchiveSection(history, target.section, row)
	case target.group != (toolGroupKey{}):
		history.focusedGroups[target.group.workerID] = target.group
		history.toggleGroup()
	}
	return m, nil
}

func (m model) keepArchiveSection(history model, key historySectionKey, row int) {
	after := history.historyLines(m.archiveWidth())
	if index := after.sectionIndex(key); index >= 0 {
		m.archive.offset = min(max(0, index-row), max(0, len(after.text)-m.archiveHeight()))
	}
}
