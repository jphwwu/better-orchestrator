package tui

import (
	"context"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

type cancellation struct {
	sendAfter bool
}

type canceledMessage struct {
	workerID     string
	requestCount int
	err          error
}

func (m *model) cancelSelected() tea.Cmd {
	if len(m.data.Workers) == 0 {
		return nil
	}

	workerID := m.data.Workers[m.selected].ID
	if m.closingWorkers[workerID] {
		return nil
	}
	if _, pending := m.cancellations[workerID]; pending {
		return nil
	}

	m.cancellations[workerID] = cancellation{}
	m.review, m.question, m.changes = nil, nil, nil
	m.focusedResult = ""
	m.offset = 0
	m.followGroup = false

	// A submitted message must reach the worker before its queue is cleared.
	if m.drafts[workerID].pending {
		return nil
	}

	return m.cancelWork(workerID)
}

func (m model) cancelWork(workerID string) tea.Cmd {
	return func() tea.Msg {
		const requestTimeout = 5 * time.Second
		ctx, cancel := context.WithTimeout(m.ctx, requestTimeout)
		defer cancel()

		result, err := m.client.Cancel(ctx, workerID)
		return canceledMessage{workerID: workerID, requestCount: len(result.RequestIDs), err: err}
	}
}

func (m *model) finishCancellation(msg canceledMessage) tea.Cmd {
	pending := m.cancellations[msg.workerID]
	delete(m.cancellations, msg.workerID)
	if msg.err != nil {
		draft := m.drafts[msg.workerID]
		draft.err = msg.err
		m.drafts[msg.workerID] = draft
		return nil
	}

	if pending.sendAfter {
		return m.sendDraft(msg.workerID)
	}

	if msg.requestCount == 0 && len(m.data.Workers) > 0 && m.data.Workers[m.selected].ID == msg.workerID {
		m.attentionNotice = "No active or queued requests"
	}

	return nil
}
