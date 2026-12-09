package tui

import (
	"context"
	"fmt"
	"slices"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

// runningRestartTimeout bounds a restart of a working request: the service
// waits up to 20 seconds for the runtime to stop, commits the partial work
// and then starts the new worker.
const runningRestartTimeout = 2 * time.Minute

// runningRestartMessage is the service's answer to the restart of a working
// request, from the model picker or, for a runtime without a catalog, the
// restart dialog.
type runningRestartMessage struct {
	picker *modelPicker
	dialog *restartDialog
	result core.RestartResult
	err    error
}

// runningRequest returns the worker's working request, which a restart could
// take over with another model. A follow-up queued behind it is the latest
// request but not the working one. The service decides the rest (ownership,
// a running review) and says why it refuses.
func (m model) runningRequest(worker core.Worker) (core.Request, bool) {
	if m.archive != nil || worker.Closed || worker.WorktreeRemoved || worker.ReviewOf != "" {
		return core.Request{}, false
	}

	for _, id := range worker.RequestIDs {
		if request, found := m.data.Requests[id]; found && request.Status == "working" && request.RestartedAs == nil {
			return request, true
		}
	}
	return core.Request{}, false
}

// stillRestartable reports whether the request an open restart names still
// works on the worker.
func (m model) stillRestartable(workerID, requestID string) bool {
	index := slices.IndexFunc(m.data.Workers, func(worker core.Worker) bool { return worker.ID == workerID })
	if index < 0 {
		return false
	}
	request, working := m.runningRequest(m.data.Workers[index])
	return working && request.RequestID == requestID
}

// reconcileRunningRestart follows an open restart of a working request after
// new data: when the request stopped working, was restarted elsewhere or its
// worker closed, the picker keeps only the model choice and the restart
// dialog closes. A restart already sent waits for its answer.
func (m *model) reconcileRunningRestart() {
	const gone = "The request no longer works; nothing was restarted"
	if picker := m.modelPicker; picker != nil && picker.running != "" && !picker.saving && !m.stillRestartable(picker.workerID, picker.running) {
		picker.running, picker.confirm = "", false
		m.modelNotice = gone
	}
	if dialog := m.restart; dialog != nil && dialog.running != "" && !dialog.pending && !m.stillRestartable(dialog.workerID, dialog.running) {
		m.restart = nil
		m.modelNotice = gone
	}
}

// sendRunningRestart asks the service, off the update loop, to restart the
// request with another model.
func (m model) sendRunningRestart(picker *modelPicker, dialog *restartDialog, input core.RestartInput) tea.Cmd {
	client, baseCtx := m.client, m.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(baseCtx, runningRestartTimeout)
		defer cancel()

		result, err := client.Restart(ctx, input)
		return runningRestartMessage{picker: picker, dialog: dialog, result: result, err: err}
	}
}

func (m *model) finishRunningRestart(msg runningRestartMessage) {
	if msg.err != nil {
		switch {
		case msg.picker != nil && m.modelPicker == msg.picker:
			m.modelPicker.saving, m.modelPicker.err = false, msg.err
		case msg.dialog != nil && m.restart == msg.dialog:
			m.restart.pending, m.restart.err = false, msg.err
		default:
			// The dialog is gone, for example after a session switch.
			m.attentionNotice = "Restart: " + oneLine(msg.err.Error())
		}
		return
	}

	if msg.picker != nil && m.modelPicker == msg.picker {
		m.modelPicker = nil
	}
	if msg.dialog != nil && m.restart == msg.dialog {
		m.restart = nil
	}
	notice := "Request restarted in worker " + oneLine(msg.result.WorkerID)
	if commit := msg.result.WIPCommit; commit != "" {
		notice += " · WIP commit " + commit[:min(len(commit), 7)]
	}
	m.modelNotice = notice
}

// readOnlyRole is the role of a worker that does not write (core's readOnly).
const readOnlyRole = "read-only"

// runningRestartLines confirm a restart: they name the model and the cancel
// of the working request before anything happens.
func (m model) runningRestartLines(workerID, requestID, choice string, width int) []string {
	s := m.theme()

	role := ""
	if index := slices.IndexFunc(m.data.Workers, func(worker core.Worker) bool { return worker.ID == workerID }); index >= 0 {
		role = m.data.Workers[index].Role
	}
	lines := []string{s.bold.Render("Restart with " + oneLine(choice) + "?")}
	text := "Cancels request " + oneLine(requestID) + " now. "
	if role == readOnlyRole {
		text += "A new worker runs the same task; the old worker goes to the archive."
	} else {
		text += "Its partial changes become a WIP commit on the worker's branch, and a new worker continues the task " +
			"in the same worktree; the old worker goes to the archive."
	}
	lines = append(lines, wrapStyled(text, width, s.warning)...)
	return lines
}

// stallSummary words a stall for the Inbox card.
func stallSummary(stall *core.Stall) string {
	quiet := time.Duration(stall.Seconds) * time.Second
	limit := time.Duration(stall.LimitSeconds) * time.Second
	return fmt.Sprintf("No answer from the model provider for %s · stall limit %s", formatMinutes(quiet), formatMinutes(limit))
}

func formatMinutes(duration time.Duration) string {
	if duration < time.Minute {
		return fmt.Sprintf("%d s", int(duration/time.Second))
	}
	return fmt.Sprintf("%d min", int(duration/time.Minute))
}
