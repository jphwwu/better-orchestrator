package tui

import (
	"context"
	"fmt"
	"slices"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

type cancellation struct {
	sendAfter bool
}

type canceledMessage struct {
	service    serviceIdentity
	sessionID  string
	workerID   string
	requestIDs []string
	err        error
}

// askCancelSelected is what Ctrl+K, the footer's cancel button and the key
// help run. A worker with work to stop gets a confirmation first; nothing is
// canceled before Enter. A worker without work is canceled at once, which only
// reports that there was nothing to stop.
func (m *model) askCancelSelected() tea.Cmd {
	if len(m.data.Workers) == 0 {
		return nil
	}

	worker := m.data.Workers[m.selected]
	if m.closingWorkers[worker.ID] || m.closeConfirmation != nil {
		return nil
	}
	if _, pending := m.cancellations[worker.ID]; pending {
		return nil
	}
	if !m.cancelHasWork(worker.ID) {
		// Canceling at once is safe only for a worker known to be idle.
		if m.workerState(worker) == stateUnknown {
			m.attentionNotice = "Unknown worker status · No active or queued requests to cancel"
			return nil
		}

		return m.cancelWorkerByID(worker.ID)
	}

	m.closeConfirmation = &closeConfirmation{workerID: worker.ID, name: worker.DisplayName(), cancel: true}
	return nil
}

// cancelHasWork is workerHasCancelableWork plus a submitted message that has
// not reached the worker yet: Enter cancels that one too.
func (m model) cancelHasWork(workerID string) bool {
	return m.workerHasCancelableWork(workerID) || m.drafts[workerID].pending
}

// cancelRequestCounts counts the requests a cancellation stops. A worker with
// work always has at least one active request.
func (m model) cancelRequestCounts(workerID string) (active, queued int) {
	for _, worker := range m.data.Workers {
		if worker.ID != workerID {
			continue
		}
		for _, requestID := range worker.RequestIDs {
			switch m.data.Requests[requestID].Status {
			case "working":
				active++
			case "queued":
				queued++
			}
		}
	}
	if active+queued == 0 && m.cancelHasWork(workerID) {
		active = 1
	}

	return active, queued
}

func (m model) cancelConfirmationLines(width int) []string {
	s := m.theme()
	active, queued := m.cancelRequestCounts(m.closeConfirmation.workerID)
	total := active + queued
	detail := fmt.Sprintf("This cancels %d %s: %d active, %d queued.", total, plural(total, "request"), active, queued)

	lines := wrapStyled("Cancel the work of "+clean(m.closeConfirmation.name)+"?", width, s.bold)
	lines = append(lines, wrapStyled(detail, width, s.text)...)
	outcome := "The worker stays and keeps its conversation."
	if m.isStarting(m.closeConfirmation.workerID) {
		outcome = "The worker is still starting and goes away with its request."
	}

	return append(lines, wrapStyled(outcome+" Enter cancels; any other key keeps the work running.", width, s.muted)...)
}

func (m model) isStarting(workerID string) bool {
	return slices.ContainsFunc(m.data.Workers, func(worker core.Worker) bool {
		return worker.ID == workerID && worker.StartupPending
	})
}

func (m model) closeConfirmationTitle() string {
	if m.closeConfirmation.interrupt != nil {
		return "Confirm interrupt and send"
	}
	if m.closeConfirmation.cancel {
		return "Confirm cancel"
	}

	return "Confirm close"
}

// confirmCancel runs when Enter answers the cancel confirmation. A worker
// whose work ended while the dialog was open has nothing left to cancel.
func (m *model) confirmCancel() tea.Cmd {
	dialog := m.closeConfirmation
	m.closeConfirmation = nil
	if dialog == nil || !m.cancelHasWork(dialog.workerID) {
		return nil
	}

	return m.cancelWorkerByID(dialog.workerID)
}

func (m *model) cancelWorkerByID(workerID string) tea.Cmd {
	if m.closingWorkers[workerID] {
		return nil
	}
	if _, pending := m.cancellations[workerID]; pending {
		return nil
	}

	m.cancellations[workerID] = cancellation{}
	delete(m.checkDifferences, workerID)
	m.review, m.question, m.changes = nil, nil, nil
	m.focusedResult = ""
	m.offset = 0
	m.followGroup = false

	// A submitted message must reach the worker before its queue is cleared.
	if m.drafts[workerID].pending {
		return nil
	}

	return m.cancelWork(m.current, workerID, m.client)
}

func (m model) cancelWork(sessionID, workerID string, client *local.Client) tea.Cmd {
	service := m.messagesFor(sessionID).service
	return func() tea.Msg {
		// The answer waits for the runtime to stop and the WIP commit.
		const requestTimeout = 40 * time.Second
		ctx, cancel := context.WithTimeout(m.ctx, requestTimeout)
		defer cancel()

		result, err := client.Cancel(ctx, workerID, core.CancelOptions{})
		if err == nil && result.WorkerID != workerID {
			err = fmt.Errorf("cancellation unconfirmed for %s", workerID)
		}
		return canceledMessage{service: service, sessionID: sessionID, workerID: workerID, requestIDs: result.RequestIDs, err: err}
	}
}

func (m *model) finishCancellation(msg canceledMessage) tea.Cmd {
	messages := m.messagesFor(msg.sessionID)
	if msg.service != (serviceIdentity{}) && msg.service != messages.service {
		return nil
	}
	pending, ok := messages.cancellations[msg.workerID]
	if !ok {
		return nil
	}
	delete(messages.cancellations, msg.workerID)
	if msg.err != nil {
		draft := messages.drafts[msg.workerID]
		draft.err = msg.err
		messages.drafts[msg.workerID] = draft
		return nil
	}

	if msg.sessionID != m.current {
		return nil
	}
	if pending.sendAfter {
		// The receipt can beat the next snapshot. Accept only the expected
		// transition to idle, even if a different request has already begun.
		d := m.drafts[msg.workerID]
		if d.target == nil || !m.hasSelectedWorker() || m.data.Workers[m.selected].ID != msg.workerID {
			return nil
		}
		expected := *d.target
		if expected.Active != "" && !slices.Contains(msg.requestIDs, expected.Active) {
			m.attentionNotice = "Cancellation unconfirmed · Draft kept"
			return nil
		}
		expected.Status, expected.Active = "ready", ""
		current := m.messageTarget(m.data.Workers[m.selected])
		stopping := expected
		stopping.Status = "canceling"
		if current != *d.target && current != expected && current != stopping {
			m.attentionNotice = "Target changed · Draft kept"
			return nil
		}
		d.target = &current
		m.drafts[msg.workerID] = d
		if _, ok := m.checkedDraft(msg.workerID, ""); ok {
			return m.submitDraft(expected, "")
		}
		return nil
	}

	if len(msg.requestIDs) == 0 && len(m.data.Workers) > 0 && m.data.Workers[m.selected].ID == msg.workerID {
		m.attentionNotice = "No active or queued requests"
	}

	return nil
}
