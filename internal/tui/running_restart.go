package tui

import (
	"context"
	"fmt"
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

// runningRequest returns the worker's latest request while it works and a
// restart could take it over with another model. The service decides the
// rest (ownership, a running review) and says why it refuses.
func (m model) runningRequest(worker core.Worker) (core.Request, bool) {
	if m.archive != nil || worker.Closed || worker.WorktreeRemoved || worker.ReviewOf != "" {
		return core.Request{}, false
	}

	request, found := m.data.Requests[worker.LatestRequestID]
	return request, found && request.Status == "working" && request.RestartedAs == nil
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

// runningRestartLines confirm a restart: they name the model and the cancel
// of the working request before anything happens.
func (m model) runningRestartLines(requestID, choice string, width int) []string {
	s := m.theme()

	worker := ""
	if m.hasSelectedWorker() {
		worker = m.data.Workers[m.selected].Role
	}
	lines := []string{s.bold.Render("Restart with " + oneLine(choice) + "?")}
	text := "Cancels request " + oneLine(requestID) + " now. "
	if worker == "read-only" {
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
