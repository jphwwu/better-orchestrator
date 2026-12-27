package tui

import (
	"context"
	"math"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
	agent "github.com/jphwwu/better-orchestrator/internal/worker"
)

const (
	failedRequestTimeout = 10 * time.Second
	restartNotice        = "Request restarted"
	retryingNotice       = "Retrying the failed request"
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

// failureCause is the status and cause of a worker's failed latest request in
// one line, or "" when its latest request did not fail.
func (m model) failureCause(worker core.Worker) string {
	request, failed := m.failedRequest(worker)
	if !failed {
		return ""
	}

	return summarizeFailure(request.Error).line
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
	workerID  string
	requestID string
	err       error
}

// retryTarget links the notice to the request the service accepted.
type retryTarget struct {
	sessionID string
	workerID  string
	requestID string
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
	m.retryNotice = retryTarget{sessionID: m.current, workerID: worker.ID}
	client, baseCtx := m.client, m.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(baseCtx, failedRequestTimeout)
		defer cancel()

		receipt, err := client.RetryFailedRequest(ctx, worker.ID)
		return retryMessage{workerID: worker.ID, requestID: receipt.RequestID, err: err}
	}
}

func (m *model) finishRetry(msg retryMessage) {
	delete(m.retrying, msg.workerID)
	switch {
	case msg.err != nil:
		m.attentionNotice = "Retry: " + oneLine(msg.err.Error())
	case m.retryNotice.workerID != msg.workerID || m.attentionNotice != "":
		return
	case msg.requestID == "":
		m.retryNotice = retryTarget{}
	default:
		m.retryNotice.requestID = msg.requestID
		m.attentionNotice = retryingNotice
	}
}

func (m model) retryNoticeFinished() bool {
	target := m.retryNotice
	data := m.data
	if target.sessionID != m.current {
		index := slices.IndexFunc(m.sessions, func(tab sessionTab) bool { return tab.info.ID == target.sessionID })
		if index < 0 {
			return true
		}
		data = m.sessions[index].snapshot()
	}
	request := data.Requests[target.requestID]
	if core.RequestFinished(request.Status) {
		return true
	}

	// An older snapshot can still contain only the original failed request.
	// Keep the notice in that case, as long as its worker is still present.
	return !slices.ContainsFunc(data.Workers, func(worker core.Worker) bool { return worker.ID == target.workerID })
}

// offersModelRestart reports whether F8 can restart a worker's failed request.
// Claude Code has no model choice.
func offersModelRestart(worker core.Worker) bool {
	return worker.Runtime != core.RuntimeClaudeCode
}

// failureLines are shown at the top of the history of a worker whose latest
// request failed: the status and cause, the actions that lead on, and the
// warning about a repeated write when the outcome is uncertain. Within fewer
// than all lines the cause is cut first, so that the actions stay.
func (m model) failureLines(worker core.Worker, width, limit int) []string {
	s := m.theme()

	request, failed := m.failedRequest(worker)
	if !failed || limit <= 0 {
		return nil
	}

	cause := m.failureCause(worker)
	actions := m.keys.ctrl("R") + " retry"
	if offersModelRestart(worker) {
		actions += " · F8 restart with another model"
	}
	lines := wordWrapStyled("✕ Request failed · "+cause, width, s.failure)
	rest := wordWrapStyled(actions+" · F1 close", width, s.muted)
	if uncertainWrite(request) && !strings.Contains(cause, agent.UncertainWriteNote) {
		rest = append(rest, wordWrapStyled(agent.UncertainWriteNote, width, s.warning)...)
	}
	if kept := max(1, limit-len(rest)); kept < len(lines) {
		lines = lines[:kept]
		lines[kept-1] = ansi.Truncate(lines[kept-1], max(0, width-1), "") + s.failure.Render("…")
	}

	lines = append(lines, rest...)
	return lines[:min(len(lines), limit)]
}

// The history lines the Inbox keeps below a pinned failure: one, which shows
// the key of the full error, and more once that is open.
const (
	failureHistoryRows   = 1
	failureFullErrorRows = 6
)

// failureConversationRows is the height of the conversation box that keeps the
// pinned failure of the selected worker whole, or 0 without one.
func (m model) failureConversationRows(width int) int {
	worker, _, failed := m.selectedFailedWorker()
	if !failed {
		return 0
	}

	history := failureHistoryRows
	if m.rawConversations[worker.ID] {
		history = failureFullErrorRows
	}
	// The frame, the separator and the input surround the two.
	return 3 + m.composerRows() + len(m.failureLines(worker, max(1, width-4), math.MaxInt)) + history
}

// uncertainWrite reports a failed request that may have changed files. A record
// of an older service says so only in the error's text.
func uncertainWrite(request core.Request) bool {
	return request.UncertainWrite || strings.Contains(request.Error, agent.UncertainWriteNote)
}

// wordWrapStyled wraps text at word boundaries so a cause stays searchable.
func wordWrapStyled(text string, width int, style lipgloss.Style) []string {
	var lines []string
	for _, line := range strings.Split(ansi.Wrap(text, max(1, width), ""), "\n") {
		lines = append(lines, style.Render(line))
	}

	return lines
}
