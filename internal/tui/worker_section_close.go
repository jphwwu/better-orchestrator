package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

// closeSelection says which workers of a scope a close takes: all of them (F1
// on a section), the failed ones or the finished ones.
type closeSelection int

const (
	closeAllWorkers closeSelection = iota
	closeFailedWorkers
	closeFinishedWorkers
)

func (selection closeSelection) matches(state workerState) bool {
	switch selection {
	case closeFailedWorkers:
		return state == stateFailed
	case closeFinishedWorkers:
		return state == stateReady || state == stateReplyUnread
	default:
		return true
	}
}

// adjective names the selection in the confirmation: "Close 2 failed workers".
func (selection closeSelection) adjective() string {
	switch selection {
	case closeFailedWorkers:
		return "failed"
	case closeFinishedWorkers:
		return "finished"
	default:
		return ""
	}
}

type sectionCloseConfirmation struct {
	key       workerSectionKey
	selection closeSelection
	// whole says that the scope is every worker of the tab, not the section of key.
	whole   bool
	workers []sectionCloseWorker
	offset  int
}

// sectionCloseWorker is one listed worker. inspected says that its worktree
// was sent for a cleanup preview when the dialog opened, pending that the
// preview has not come back.
type sectionCloseWorker struct {
	worker    core.Worker
	inspected bool
	pending   bool
	preview   core.CleanupPreview
	err       error
}

type sectionClosePreviewMessage struct {
	dialog   *sectionCloseConfirmation
	workerID string
	preview  core.CleanupPreview
	err      error
}

type sectionCloseResult struct {
	total, remaining, failed int
	// skipped counts the workers that a close for idle workers left open
	// because they had work again.
	skipped      int
	idleOnly     bool
	firstError   error
	unconfirmed  int
	firstWarning string
}

// sectionClose is the open confirmation for a section, or nil.
func (m model) sectionClose() *sectionCloseConfirmation {
	if m.closeConfirmation == nil {
		return nil
	}

	return m.closeConfirmation.section
}

// focusedSectionForClose uses the header selection, even if its workers are folded.
func (m model) focusedSectionForClose() (workerSection, bool) {
	if m.focusedSection == nil {
		return workerSection{}, false
	}

	key, _ := m.selectedSection()
	for _, section := range m.workerSections() {
		if section.key == key {
			return section, slices.ContainsFunc(section.workers, func(entry sectionWorker) bool {
				worker := m.data.Workers[entry.index]
				return !worker.Closed && !m.closingWorkers[worker.ID]
			})
		}
	}

	return workerSection{}, false
}

// confirmBulkClose asks to close the failed or the finished workers of the
// selected section, or of the whole tab when the list has no sections or the
// Inbox is shown: the Inbox is a flat table, and the selection of the main
// list behind it is stale.
func (m *model) confirmBulkClose(client workerCloseClient, selection closeSelection) tea.Cmd {
	tab, _ := m.currentTab()
	name := oneLine(tab.info.Label)
	if name == "" {
		name = "this tab"
	}

	dialog := &sectionCloseConfirmation{selection: selection, whole: true}
	indices := make([]int, len(m.data.Workers))
	for index := range indices {
		indices[index] = index
	}
	if key, grouped := m.selectedSection(); grouped && !m.inboxShown() {
		for _, section := range m.workerSections() {
			if section.key == key {
				dialog.key, dialog.whole, name = key, false, section.label
				indices = indices[:0]
				for _, entry := range section.workers {
					indices = append(indices, entry.index)
				}
				break
			}
		}
	}

	commands := m.fillCloseDialog(client, dialog, indices)
	if len(dialog.workers) == 0 {
		m.attentionNotice = "No " + selection.adjective() + " workers to close in " + oneLine(name)
		return nil
	}

	m.closeConfirmation = &closeConfirmation{name: name, client: client, section: dialog}
	return tea.Batch(commands...)
}

func (m *model) confirmSectionClose(client workerCloseClient) tea.Cmd {
	section, ok := m.focusedSectionForClose()
	if !ok {
		return nil
	}

	dialog := &sectionCloseConfirmation{key: section.key}
	indices := make([]int, 0, len(section.workers))
	for _, entry := range section.workers {
		indices = append(indices, entry.index)
	}

	commands := m.fillCloseDialog(client, dialog, indices)
	m.closeConfirmation = &closeConfirmation{name: section.label, client: client, section: dialog}
	return tea.Batch(commands...)
}

// fillCloseDialog lists the open workers at indices that the dialog's
// selection takes, and returns the commands that inspect their worktrees.
func (m model) fillCloseDialog(client workerCloseClient, dialog *sectionCloseConfirmation, indices []int) []tea.Cmd {
	var commands []tea.Cmd
	for _, index := range indices {
		worker := m.data.Workers[index]
		if worker.Closed || m.closingWorkers[worker.ID] || !dialog.selection.matches(m.workerState(worker)) {
			continue
		}

		inspect := hasCountableWorktree(worker)
		dialog.workers = append(dialog.workers, sectionCloseWorker{worker: worker, inspected: inspect, pending: inspect})
		if inspect {
			commands = append(commands, loadSectionClosePreview(m.ctx, client, dialog, worker.ID))
		}
	}

	return commands
}

// loadSectionClosePreview reuses the F6 inspection without removing anything.
func loadSectionClosePreview(parent context.Context, client workerCloseClient, dialog *sectionCloseConfirmation, workerID string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(parent, cleanupRequestTimeout)
		defer cancel()

		preview, err := client.PreviewCleanup(ctx, workerID)
		return sectionClosePreviewMessage{dialog: dialog, workerID: workerID, preview: preview, err: err}
	}
}

func (m *model) finishSectionClosePreview(msg sectionClosePreviewMessage) {
	if m.sectionClose() != msg.dialog {
		return
	}

	for i := range msg.dialog.workers {
		entry := &msg.dialog.workers[i]
		if entry.worker.ID == msg.workerID {
			entry.pending, entry.preview, entry.err = false, msg.preview, msg.err
			return
		}
	}
}

// reconcileSectionClose refreshes the listed workers without adding new ones.
func (m *model) reconcileSectionClose() {
	dialog := m.closeConfirmation.section
	if !dialog.whole && dialog.key.mode != m.workerGrouping() {
		m.closeConfirmation = nil
		return
	}

	members := make(map[string]core.Worker, len(dialog.workers))
	for index, worker := range m.data.Workers {
		if worker.Closed || m.closingWorkers[worker.ID] || !dialog.selection.matches(m.workerState(worker)) {
			continue
		}
		if dialog.whole || m.sectionKey(index) == dialog.key {
			members[worker.ID] = worker
		}
	}

	remaining := dialog.workers[:0]
	for _, entry := range dialog.workers {
		if worker, present := members[entry.worker.ID]; present {
			entry.worker = worker
			remaining = append(remaining, entry)
		}
	}

	dialog.workers = remaining
	if len(dialog.workers) == 0 {
		m.closeConfirmation = nil
	}
}

func (dialog *sectionCloseConfirmation) pending() bool {
	return slices.ContainsFunc(dialog.workers, func(entry sectionCloseWorker) bool { return entry.pending })
}

func (m *model) closeSection(dialog *closeConfirmation) tea.Cmd {
	workers := dialog.section.workers
	result := &sectionCloseResult{total: len(workers), remaining: len(workers), idleOnly: dialog.section.selection != closeAllWorkers}
	commands := make([]tea.Cmd, 0, len(workers))
	for _, entry := range workers {
		commands = append(commands, m.closeWorker(dialog.client, entry.worker.ID, result))
	}

	m.attentionNotice = fmt.Sprintf("Closing %d workers…", len(workers))
	return tea.Batch(commands...)
}

func (m *model) finishSectionClose(msg workerClosedMessage) {
	result := msg.section
	result.remaining--
	if result.idleOnly && errors.Is(msg.err, core.ErrWorkerCloseRefused) {
		result.skipped++
	} else if msg.err != nil {
		result.failed++
		if result.firstError == nil {
			result.firstError = msg.err
		}
	} else if msg.result.CleanupUnconfirmed != "" {
		result.unconfirmed++
		if result.firstWarning == "" {
			result.firstWarning = oneLine(msg.workerID) + " · " + oneLine(msg.result.CleanupUnconfirmed)
		}
	}

	if result.remaining != 0 || msg.sessionID != m.current {
		return
	}
	skipped := ""
	if result.skipped > 0 {
		skipped = fmt.Sprintf(" · %d skipped, no longer idle", result.skipped)
	}
	if result.unconfirmed > 0 {
		// Put the next step and all counts ahead of potentially long details.
		closed := result.total - result.skipped - result.failed
		notice := fmt.Sprintf("Cleanup unconfirmed (%d) · Check git worktree list", result.unconfirmed)
		if result.failed > 0 {
			notice += fmt.Sprintf(" · %d failed", result.failed)
		}
		if result.skipped > 0 {
			notice += fmt.Sprintf(" · %d skipped (busy)", result.skipped)
		}
		notice += fmt.Sprintf(" · %d closed", closed)
		if result.firstError != nil {
			notice += " · " + oneLine(result.firstError.Error())
		}
		m.attentionNotice = notice + " · " + result.firstWarning
		return
	}
	if result.failed > 0 {
		m.attentionNotice = fmt.Sprintf("Close section: %d of %d failed · %s", result.failed, result.total, oneLine(result.firstError.Error())) + skipped
		return
	}

	m.attentionNotice = fmt.Sprintf("Workers closed: %d · History saved", result.total-result.skipped) + skipped
}

func (m model) sectionCloseLines(width int) []string {
	dialog := m.closeConfirmation.section
	s := m.theme()
	count := len(dialog.workers)
	heading := fmt.Sprintf("Close %d %s in %s?", count, strings.TrimSpace(dialog.selection.adjective()+" "+plural(count, "worker")), oneLine(m.closeConfirmation.name))
	lines := []string{s.bold.Render(ansi.Truncate(heading, width, "…"))}

	rows := m.sectionCloseRows(width)
	start, size := m.sectionCloseWindow(len(rows))
	end := start + size
	lines = append(lines, rows[start:end]...)
	if end < len(rows) {
		below := len(rows) - end
		hint := fmt.Sprintf("%d %s below · ↑/↓ to scroll", below, plural(below, "line"))
		lines = append(lines, s.muted.Render(ansi.Truncate(hint, width, "…")))
	} else if start > 0 {
		hint := fmt.Sprintf("%d %s above · ↑/↓ to scroll", start, plural(start, "line"))
		lines = append(lines, s.muted.Render(ansi.Truncate(hint, width, "…")))
	}

	return lines
}

func (m model) sectionCloseRows(width int) []string {
	s := m.theme()
	var rows []string
	for _, entry := range m.closeConfirmation.section.workers {
		info := m.cardInfo(entry.worker)
		prefix, suffix := info.state.styled(s)+" ", " · "+info.word
		name := oneLine(entry.worker.DisplayName())
		name = ansi.Truncate(name, max(0, width-lipgloss.Width(prefix+suffix)), "…")
		line := prefix + s.bold.Render(name) + s.muted.Render(suffix)
		rows = append(rows, ansi.Truncate(line, width, "…"))
		for _, warning := range m.sectionCloseWarnings(entry) {
			rows = append(rows, s.warning.Render(ansi.Truncate("  ! "+warning, width, "…")))
		}
	}

	return rows
}

func (m model) sectionCloseWarnings(entry sectionCloseWorker) []string {
	worker := entry.worker
	var warnings []string
	active := workingStatus(worker.Status) || slices.ContainsFunc(worker.RequestIDs, func(id string) bool {
		return workingStatus(m.data.Requests[id].Status)
	})
	if active {
		warnings = append(warnings, "Cancels active and queued requests")
	}
	if !knownStatus(worker.Status) {
		warnings = append(warnings, "Unknown status, it may still be working")
	}

	counts := countAttention(m.workerAttention(m.current, m.data, worker))
	if counts[approvalAttention] > 0 || worker.Status == "awaiting approval" {
		warnings = append(warnings, "Pending approval")
	}
	if counts[questionAttention] > 0 || worker.Status == "awaiting answer" {
		warnings = append(warnings, "Pending question")
	}
	if state := m.workerState(worker); state == stateReplyUnread || state == stateUnknown && counts[replyAttention] > 0 {
		warnings = append(warnings, "Unread reply")
	}
	if !entry.inspected {
		return warnings
	}
	if entry.pending {
		return append(warnings, "Checking worktree…")
	}
	if entry.err != nil {
		return append(warnings, "Worktree preview unavailable: "+oneLine(entry.err.Error()))
	}
	if entry.preview.Blocked != "" && len(entry.preview.Changes) == 0 && !entry.preview.ContentVerified {
		return append(warnings, oneLine(entry.preview.Blocked))
	}
	if entry.preview.Head == "" {
		warnings = append(warnings, "Worktree preview unavailable")
	}
	if len(entry.preview.Changes) > 0 {
		warnings = append(warnings, "Uncommitted files")
	}
	if len(entry.preview.Unmerged) > 0 {
		warning := "Unmerged commits"
		if branch := oneLine(entry.preview.Branch); branch != "" {
			warning += " on " + branch
		}
		warnings = append(warnings, warning)
	}

	return warnings
}

// sectionCloseWindow leaves one row for the heading and, when needed, one for the scroll hint.
func (m model) sectionCloseWindow(total int) (start, size int) {
	size = m.reviewHeight() - 1
	if total > size {
		size = max(0, size-1)
	}

	start = min(m.closeConfirmation.section.offset, max(0, total-size))
	return start, min(size, total-start)
}

func (m *model) scrollSectionClose(delta int) {
	if m.sectionClose() == nil {
		return
	}

	total := len(m.sectionCloseRows(m.reviewWidth()))
	start, size := m.sectionCloseWindow(total)
	m.closeConfirmation.section.offset = min(max(0, start+delta), total-size)
}
