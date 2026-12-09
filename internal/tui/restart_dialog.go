package tui

import (
	"context"
	"errors"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

// restartDialog asks for the provider/model an OpenCode worker restarts with.
// Codex workers use the model picker instead, which knows their catalog.
type restartDialog struct {
	workerID string
	task     string
	// running is the working request this dialog restarts; empty for the
	// restart of a failed request. confirm shows the confirmation that names
	// the cancel.
	running string
	runtime core.Runtime
	confirm bool
	draft
}

type restartResult struct {
	dialog *restartDialog
	err    error
}

func (m *model) openRestart(worker core.Worker, request core.Request) {
	model := []rune(worker.ModelSettings.Model)
	m.restart = &restartDialog{
		workerID: worker.ID, task: oneLine(request.Task),
		draft: draft{text: model, cursor: len(model)},
	}
}

// openRunningRestart asks for the model a working request restarts with,
// for a runtime without a model catalog.
func (m *model) openRunningRestart(worker core.Worker, request core.Request) {
	m.openRestart(worker, request)
	m.restart.running, m.restart.runtime = request.RequestID, worker.Runtime
}

func (m model) restartKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyCtrlC:
		return m.trigger("quit")
	case tea.KeyEsc:
		return m.trigger("esc")
	case tea.KeyEnter:
		return m.trigger("restart-worker")
	}

	if !m.restart.pending && !m.restart.confirm {
		if msg.Type == tea.KeyCtrlU {
			m.restart.text, m.restart.cursor = nil, 0
		} else {
			if msg.Paste {
				msg.Runes = []rune(ansi.Strip(string(msg.Runes)))
			}
			m.restart.editText(msg)
		}
	}

	return m, nil
}

func (m model) updateRestart(action string) (tea.Model, tea.Cmd) {
	if action == "quit" {
		return m, tea.Quit
	}

	if m.restart.pending {
		return m, nil
	}

	switch action {
	case "esc":
		if m.restart.confirm {
			m.restart.confirm = false
		} else {
			m.restart = nil
		}
	case "restart-worker":
		dialog := m.restart
		model := strings.TrimSpace(string(dialog.text))
		if dialog.running != "" {
			return m.restartRunning(dialog, model)
		}
		if !strings.Contains(model, "/") {
			dialog.err = errors.New("specify the model as provider/model")
			return m, nil
		}

		dialog.pending, dialog.err = true, nil
		client, baseCtx := m.client, m.ctx
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(baseCtx, failedRequestTimeout)
			defer cancel()

			_, err := client.RestartWithModel(ctx, dialog.workerID, codex.ModelSettings{Model: model})
			return restartResult{dialog: dialog, err: err}
		}
	}

	return m, nil
}

// restartRunning confirms, then sends, the restart of a working request.
func (m model) restartRunning(dialog *restartDialog, model string) (tea.Model, tea.Cmd) {
	switch {
	case model == "":
		dialog.err = errors.New("name the model to restart with")
		return m, nil
	case dialog.runtime == core.RuntimeOpenCode && !strings.Contains(model, "/"):
		dialog.err = errors.New("specify the model as provider/model")
		return m, nil
	case !dialog.confirm:
		dialog.confirm, dialog.err = true, nil
		return m, nil
	}

	dialog.pending, dialog.err = true, nil
	return m, m.sendRunningRestart(nil, dialog, core.RestartInput{RequestID: dialog.running, Model: model})
}

func (d restartDialog) title() string {
	if d.running != "" {
		return "Restart working request"
	}
	return "Restart failed request"
}

func (m model) restartLines(width int) []string {
	s, d := m.theme(), m.restart
	if d.running == "" {
		return d.lines(s, width)
	}

	var lines []string
	if d.confirm {
		lines = m.runningRestartLines(d.workerID, d.running, strings.TrimSpace(string(d.text)), width)
	} else {
		lines = wrapStyled("Restarts the working task with another model: "+d.task, width, s.muted)
		lines = append(lines, s.muted.Render("Model to continue with"), d.inputText(s, width))
	}
	if d.err != nil {
		lines = append(lines, wrapStyled(clean(d.err.Error()), width, s.failure)...)
	}
	return lines
}

func (d restartDialog) lines(s *theme, width int) []string {
	lines := wrapStyled("Reruns the failed task in the same worktree: "+d.task, width, s.muted)
	lines = append(lines, s.muted.Render("Model as provider/model, for example opencode-go/glm-5.3"), d.inputText(s, width))
	if d.err != nil {
		lines = append(lines, wrapStyled(clean(d.err.Error()), width, s.failure)...)
	}

	return lines
}
