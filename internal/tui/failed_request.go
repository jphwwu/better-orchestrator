package tui

import (
	"context"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

const (
	failedRequestTimeout = 10 * time.Second
	restartNotice        = "Request restarted"
)

// failedRequest returns the worker's latest request when it failed and the
// worker can still run it again.
func (m model) failedRequest(worker core.Worker) (core.Request, bool) {
	if m.archive != nil || worker.Closed || worker.WorktreeRemoved || worker.Status != "ready" {
		return core.Request{}, false
	}

	request, found := m.data.Requests[worker.LatestRequestID]
	return request, found && request.Status == "failed"
}

// failureCause is the first line of the error of a worker's failed latest
// request, or "" when there is none.
func (m model) failureCause(worker core.Worker) string {
	request, failed := m.failedRequest(worker)
	if !failed {
		return ""
	}

	line, _, _ := strings.Cut(strings.TrimSpace(clean(request.Error)), "\n")
	return oneLine(line)
}

// selectedFailedWorker returns the selected worker and its failed request.
func (m model) selectedFailedWorker() (core.Worker, core.Request, bool) {
	if !m.hasSelectedWorker() {
		return core.Worker{}, core.Request{}, false
	}

	worker := m.data.Workers[m.selected]
	request, failed := m.failedRequest(worker)
	return worker, request, failed
}

type retryMessage struct {
	workerID string
	err      error
}

// retrySelected runs the selected worker's failed request again.
func (m *model) retrySelected() tea.Cmd {
	worker, _, failed := m.selectedFailedWorker()
	if !failed {
		m.attentionNotice = "No failed request to retry"
		return nil
	}
	if m.retrying[worker.ID] {
		return nil
	}

	if m.retrying == nil {
		m.retrying = make(map[string]bool)
	}
	m.retrying[worker.ID] = true
	client, baseCtx := m.client, m.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(baseCtx, failedRequestTimeout)
		defer cancel()

		_, err := client.RetryFailedRequest(ctx, worker.ID)
		return retryMessage{workerID: worker.ID, err: err}
	}
}

func (m *model) finishRetry(msg retryMessage) {
	delete(m.retrying, msg.workerID)
	if msg.err != nil {
		m.attentionNotice = "Retry: " + oneLine(msg.err.Error())
		return
	}

	m.attentionNotice = "Retrying the failed request"
}

// failureLines are shown at the top of the history of a worker whose latest
// request failed: the cause and the actions that lead on.
func (m model) failureLines(worker core.Worker, width int) []string {
	s := m.theme()

	cause := m.failureCause(worker)
	if cause == "" {
		return nil
	}

	lines := wordWrapStyled("✕ Request failed · "+cause, width, s.failure)
	return append(lines, wordWrapStyled(m.keys.ctrl("R")+" retry · F8 restart with another model · F1 close", width, s.muted)...)
}

// wordWrapStyled wraps text at word boundaries so a cause stays searchable.
func wordWrapStyled(text string, width int, style lipgloss.Style) []string {
	var lines []string
	for _, line := range strings.Split(ansi.Wrap(text, max(1, width), ""), "\n") {
		lines = append(lines, style.Render(line))
	}

	return lines
}
