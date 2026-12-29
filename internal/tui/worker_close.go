package tui

import (
	"context"
	"fmt"
	"slices"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

type closeConfirmation struct {
	workerID string
	name     string
	client   workerCloseClient
	section  *sectionCloseConfirmation
	// cancel makes this the confirmation of Ctrl+K, which cancels the work of
	// the worker and keeps the worker.
	cancel    bool
	interrupt *interruptConfirmation
}

type workerCloseClient interface {
	CloseWorkerResult(context.Context, string) (core.CloseResult, error)
	// CloseIdleWorkerResult refuses with core.ErrWorkerCloseRefused a worker that has work.
	CloseIdleWorkerResult(context.Context, string) (core.CloseResult, error)
	PreviewCleanup(context.Context, string) (core.CleanupPreview, error)
}

type workerClosedMessage struct {
	service   serviceIdentity
	sessionID string
	workerID  string
	err       error
	// result says what became of the worker's worktree.
	result  core.CloseResult
	section *sectionCloseResult
}

func (m *model) confirmClose(client workerCloseClient) tea.Cmd {
	if m.focusedSection != nil && !m.inboxShown() {
		return m.confirmSectionClose(client)
	}
	if !m.hasSelectedWorker() {
		return nil
	}

	worker := m.data.Workers[m.selected]
	if !worker.Closed && !m.closingWorkers[worker.ID] {
		m.closeConfirmation = &closeConfirmation{workerID: worker.ID, name: worker.DisplayName(), client: client}
	}

	return nil
}

func (m model) closeConfirmationKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if msg.Paste || msg.Alt {
		return m, nil
	}

	if dialog := m.closeConfirmation.interrupt; dialog != nil {
		if msg.Type == tea.KeyEnter {
			cmd := m.confirmInterrupt(dialog)
			return m, cmd
		}
		m.closeConfirmation = nil
		return m, nil
	}
	if m.closeConfirmation.cancel {
		// Only Enter cancels; Ctrl+C and every other key keep the work.
		if msg.Type == tea.KeyEnter {
			return m.closeConfirmationAction("confirm-cancel")
		}
		return m.closeConfirmationAction("esc")
	}

	switch msg.Type {
	case tea.KeyCtrlC:
		return m.closeConfirmationAction("quit")
	case tea.KeyEsc:
		return m.closeConfirmationAction("esc")
	case tea.KeyEnter:
		return m.closeConfirmationAction("confirm-close")
	case tea.KeyUp:
		return m.closeConfirmationAction("up")
	case tea.KeyDown:
		return m.closeConfirmationAction("down")
	case tea.KeyPgUp, tea.KeyCtrlU:
		return m.closeConfirmationAction("pgup")
	case tea.KeyPgDown, tea.KeyCtrlD:
		return m.closeConfirmationAction("pgdown")
	}

	return m, nil
}

func (m model) closeConfirmationAction(action string) (tea.Model, tea.Cmd) {
	if m.closeConfirmation.interrupt != nil {
		if action == "esc" {
			m.closeConfirmation = nil
		}
		return m, nil
	}
	if m.closeConfirmation.cancel {
		switch action {
		case "confirm-cancel":
			cmd := m.confirmCancel()
			return m, cmd
		case "up", "down", "pgup", "pgdown":
			return m, nil
		}

		// Quit and every other action keep the work running.
		m.closeConfirmation = nil
		return m, nil
	}

	switch action {
	case "quit":
		return m, tea.Quit
	case "esc":
		m.closeConfirmation = nil
	case "confirm-close":
		dialog := m.closeConfirmation
		if dialog.section != nil && dialog.section.pending() {
			return m, nil
		}

		m.closeConfirmation = nil
		if dialog.section != nil {
			cmd := m.closeSection(dialog)
			return m, cmd
		}

		cmd := m.closeWorker(dialog.client, dialog.workerID, nil)
		return m, cmd
	case "up":
		m.scrollSectionClose(-1)
	case "down":
		m.scrollSectionClose(1)
	case "pgup":
		m.scrollSectionClose(-max(1, m.reviewHeight()-2))
	case "pgdown":
		m.scrollSectionClose(max(1, m.reviewHeight()-2))
	}

	return m, nil
}

func (m model) closeConfirmationLines(width int) []string {
	if m.closeConfirmation.interrupt != nil {
		return m.interruptLines(width)
	}
	if m.closeConfirmation.cancel {
		return m.cancelConfirmationLines(width)
	}
	if m.closeConfirmation.section != nil {
		return m.sectionCloseLines(width)
	}

	s := m.theme()
	lines := wrapStyled("Close "+clean(m.closeConfirmation.name)+"?", width, s.bold)
	lines = append(lines, wrapStyled("This stops the worker and cancels its active and queued requests.", width, s.text)...)
	lines = append(lines, wrapStyled("The conversation stays in the archive.", width, s.muted)...)
	return append(lines, wrapStyled("A writer that holds nothing, or whose commits are in origin/main, loses its worktree and branch; otherwise both stay.", width, s.muted)...)
}

func (m *model) closeWorker(client workerCloseClient, workerID string, section *sectionCloseResult) tea.Cmd {
	if m.closingWorkers == nil {
		m.closingWorkers = make(map[string]bool)
	}

	m.closingWorkers[workerID] = true
	m.review, m.question, m.changes = nil, nil, nil
	m.attentionNotice = "Closing worker…"
	parent, sessionID, service := m.ctx, m.current, m.service
	return func() tea.Msg {
		// The close waits for the worker to stop and then for the removal of
		// its worktree, which has its own budget of ten seconds.
		const closeTimeout = 30 * time.Second
		ctx, cancel := context.WithTimeout(parent, closeTimeout)
		defer cancel()

		closeWorker := client.CloseWorkerResult
		if section != nil && section.idleOnly {
			closeWorker = client.CloseIdleWorkerResult
		}
		result, err := closeWorker(ctx, workerID)
		return workerClosedMessage{service: service, sessionID: sessionID, workerID: workerID, err: err, result: result, section: section}
	}
}

func (m *model) finishWorkerClose(msg workerClosedMessage) {
	messages := m.messagesFor(msg.sessionID)
	if msg.service != (serviceIdentity{}) && msg.service != messages.service {
		return
	}
	delete(messages.closingWorkers, msg.workerID)
	if msg.err == nil {
		delete(messages.drafts, msg.workerID)
	}
	if msg.section != nil {
		m.finishSectionClose(msg)
		return
	}
	if msg.sessionID != m.current {
		return
	}

	if msg.err != nil {
		m.attentionNotice = "Close worker: " + clean(msg.err.Error())
	} else {
		m.attentionNotice = "Worker closed · History saved" + closedWorktreeNotice(msg.result)
	}
}

func (m model) closeWorkerButton() button {
	return button{key: "F1", label: "close", action: "close-worker", compact: true}
}

func (m *model) clearUnavailableCloseConfirmation() {
	if m.closeConfirmation == nil || m.closeConfirmation.interrupt != nil {
		return
	}
	if m.closeConfirmation.section != nil {
		m.reconcileSectionClose()
		return
	}
	if m.closeConfirmation.cancel {
		if !m.cancelHasWork(m.closeConfirmation.workerID) {
			m.closeConfirmation = nil
			// The user may be about to press Enter for the dialog.
			m.ignoreEnterUntil = m.now().Add(300 * time.Millisecond)
		}
		return
	}

	for _, worker := range m.data.Workers {
		if worker.ID == m.closeConfirmation.workerID && !worker.Closed {
			return
		}
	}
	m.closeConfirmation = nil
}

// Only announce workers the TUI previously listed. Discovery and refresh
// can both observe the same close.
func (m *model) noticeClosedWorkers(previous []core.Worker, next core.Snapshot) {
	if len(next.AutoClosed) == 0 {
		return
	}
	for _, w := range previous {
		if m.announcedClosures[w.ID] || !slices.Contains(next.AutoClosed, w.ID) {
			continue
		}
		if m.announcedClosures == nil {
			m.announcedClosures = make(map[string]bool)
		}
		m.announcedClosures[w.ID] = true
		m.closureNotices = append(m.closureNotices, oneLine(w.DisplayName()))
	}
}

// Leave each name on screen long enough to read when a run closes together.
func (m *model) showNextClosureNotice() {
	if len(m.closureNotices) == 0 || m.now().Before(m.nextClosureNotice) {
		return
	}
	m.attentionNotice = "Closed automatically: " + m.closureNotices[0]
	m.closureNotices = m.closureNotices[1:]
	m.nextClosureNotice = m.now().Add(3 * time.Second)
}

// closedWorktreeNotice says what a close did to the worker's worktree, or
// returns "" for a worker without one.
func closedWorktreeNotice(result core.CloseResult) string {
	ignored := ""
	if count := len(result.IgnoredFilesRemoved); count > 0 {
		ignored = fmt.Sprintf(" · %d ignored %s deleted", count, map[bool]string{true: "entry", false: "entries"}[count == 1])
	}

	switch {
	case result.CleanupUnconfirmed != "" && result.WorktreeRemoved:
		return " · Worktree removed, branch unconfirmed" + ignored + " · " + oneLine(result.CleanupUnconfirmed)
	case result.CleanupUnconfirmed != "":
		return " · Cleanup unconfirmed · " + oneLine(result.CleanupUnconfirmed)
	case result.WorktreeRemoved && result.BranchRemoved && ignored == "":
		return " · Unchanged worktree and branch removed"
	case result.WorktreeRemoved && result.BranchRemoved:
		return " · Worktree and branch removed" + ignored
	case result.WorktreeRemoved:
		return " · Worktree removed, branch kept" + ignored
	case result.WorktreeKept != "":
		return " · Worktree kept: " + oneLine(result.WorktreeKept)
	}

	return ""
}
