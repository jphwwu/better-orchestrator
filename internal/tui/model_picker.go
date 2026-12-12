package tui

import (
	"context"
	"errors"
	"slices"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

const modelPickerTimeout = 10 * time.Second
const modelPickerControlRows = 4

type modelPicker struct {
	workerID string
	current  codex.ModelSettings
	pending  *codex.ModelSettings
	options  []codex.ModelOption
	model    int
	effort   int
	restart  bool
	// running is the working request Ctrl+R restarts with the chosen model;
	// Enter still queues the model for the next request.
	running string
	// confirm shows the confirmation of that restart, which names the cancel.
	confirm bool
	loading bool
	saving  bool
	err     error
}

type modelOptionsMessage struct {
	picker  *modelPicker
	catalog core.WorkerModelCatalog
	err     error
}

type modelSavedMessage struct {
	picker *modelPicker
	err    error
}

func (m *model) openModelPicker() tea.Cmd {
	if len(m.data.Workers) == 0 {
		return nil
	}

	worker := m.data.Workers[m.selected]
	request, restart := m.failedRequest(worker)
	if restart && (worker.Runtime == core.RuntimeOpenCode || worker.Runtime == core.RuntimeCopilot) {
		// OpenCode has no catalog to pick from, so the user types provider/model;
		// a Copilot CLI user types a model ID of the catalog list_models shows.
		m.openRestart(worker, request)
		return nil
	}

	running, working := m.runningRequest(worker)
	if !restart && working && worker.Runtime != "" && worker.Runtime != core.RuntimeCodex {
		// Only Codex has a catalog; the others type the model to restart with.
		m.openRunningRestart(worker, running)
		return nil
	}

	picker := &modelPicker{
		workerID: worker.ID, current: worker.ModelSettings, pending: worker.PendingModelSettings, loading: true,
		restart: restart,
	}
	if !restart && working {
		picker.running = running.RequestID
	}
	m.modelPicker, m.modelNotice = picker, ""
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(m.ctx, modelPickerTimeout)
		defer cancel()

		catalog, err := m.client.WorkerModelOptions(ctx, picker.workerID)
		return modelOptionsMessage{picker: picker, catalog: catalog, err: err}
	}
}

func (p *modelPicker) load(catalog core.WorkerModelCatalog, err error) {
	p.loading, p.err = false, err
	if err != nil {
		return
	}

	p.current, p.pending = catalog.Current, catalog.Pending
	for _, option := range slices.Concat(catalog.Options, catalog.Families) {
		if option.Model != "" && len(option.SupportedEfforts) > 0 {
			p.options = append(p.options, option)
		}
	}

	if len(p.options) == 0 {
		p.err = errors.New("Codex returned no selectable models")
		return
	}

	settings := p.current
	if p.pending != nil {
		settings = *p.pending
	}

	index := slices.IndexFunc(p.options, func(option codex.ModelOption) bool { return option.Model == settings.Model })
	if index < 0 {
		index = max(0, slices.IndexFunc(p.options, func(option codex.ModelOption) bool { return option.IsDefault }))
	}

	p.selectModel(index)
	if effort := p.effortIndex(settings.Effort); effort >= 0 && p.options[index].Model == settings.Model {
		p.effort = effort
	}
}

func (p *modelPicker) selectModel(index int) {
	p.model = min(max(index, 0), len(p.options)-1)
	p.effort = max(0, p.effortIndex(p.options[p.model].DefaultEffort))
}

func (p *modelPicker) effortIndex(effort string) int {
	return slices.IndexFunc(p.options[p.model].SupportedEfforts, func(option codex.ModelEffort) bool {
		return option.Effort == effort
	})
}

func (p *modelPicker) choice() codex.ModelSettings {
	option := p.options[p.model]
	return codex.ModelSettings{Model: option.Model, Effort: option.SupportedEfforts[p.effort].Effort}
}

func (m model) modelPickerAction(action string) (tea.Model, tea.Cmd) {
	picker := m.modelPicker
	switch action {
	case "quit":
		return m, tea.Quit
	case "esc":
		switch {
		case picker.saving:
		case picker.confirm:
			picker.confirm = false
		default:
			m.modelPicker = nil
		}
		return m, nil
	}

	if picker.loading || picker.saving || len(picker.options) == 0 {
		return m, nil
	}

	if picker.confirm {
		if action == "apply-model" {
			picker.saving, picker.err = true, nil
			settings := picker.choice()
			return m, m.sendRunningRestart(picker, nil, core.RestartInput{RequestID: picker.running, Model: settings.Model, Effort: &settings.Effort})
		}
		return m, nil
	}

	switch action {
	case "restart-running":
		if picker.running != "" {
			picker.confirm, picker.err = true, nil
		}
	case "up", "down":
		next := picker.model - 1
		if action == "down" {
			next = picker.model + 1
		}
		if next >= 0 && next < len(picker.options) {
			picker.selectModel(next)
		}
	case "left":
		picker.effort = max(0, picker.effort-1)
	case "right":
		picker.effort = min(len(picker.options[picker.model].SupportedEfforts)-1, picker.effort+1)
	case "apply-model":
		picker.saving, picker.err = true, nil
		settings := picker.choice()
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(m.ctx, modelPickerTimeout)
			defer cancel()

			var err error
			if picker.restart {
				_, err = m.client.RestartWithModel(ctx, picker.workerID, settings)
			} else {
				err = m.client.QueueWorkerModel(ctx, picker.workerID, settings)
			}
			return modelSavedMessage{picker: picker, err: err}
		}
	}

	return m, nil
}

func (m model) modelPickerLines() []string {
	s := m.theme()

	picker := m.modelPicker
	current := "Current " + modelSettingLabel(picker.current.Model) + " · " + modelSettingLabel(picker.current.Effort)
	if picker.loading {
		return []string{current, s.muted.Render("Loading Codex models…")}
	}

	if len(picker.options) == 0 {
		return append([]string{current}, wrapStyled(clean(picker.err.Error()), m.width-4, s.failure)...)
	}

	chosen := picker.choice()
	if picker.confirm {
		lines := append([]string{current}, m.runningRestartLines(picker.workerID, picker.running, chosen.Model+" · "+chosen.Effort, m.width-4)...)
		switch {
		case picker.saving:
			lines = append(lines, s.muted.Render("Canceling the request and starting the new worker…"))
		case picker.err != nil:
			lines = append(lines, wrapStyled(clean(picker.err.Error()), m.width-4, s.failure)...)
		}
		return lines
	}
	next := "Next " + oneLine(chosen.Model) + " · " + oneLine(chosen.Effort)
	hint := s.muted.Render("↑/↓ model · ←/→ reasoning")
	if picker.running != "" {
		hint = s.muted.Render("↑/↓ model · ←/→ reasoning · Enter for the next request · Ctrl+R restarts the working request now")
	}
	switch {
	case picker.saving:
		hint = s.muted.Render("Saving model choice…")
	case picker.err != nil:
		hint = s.failure.Render(oneLine(picker.err.Error()))
	}

	efforts := "Reasoning "
	for _, choice := range m.modelPickerEfforts() {
		efforts += choice.text + " "
	}

	lines := []string{current, s.bold.Render(next), efforts, hint}
	first, last := m.modelPickerVisible()
	for index := first; index < last; index++ {
		marker, style := "  ", s.text
		if index == picker.model {
			marker, style = "› ", s.accent
		}
		lines = append(lines, style.Render(marker+oneLine(picker.options[index].Model)))
	}

	return lines
}

func (m model) modelPickerVisible() (int, int) {
	picker := m.modelPicker
	rows := max(1, m.geometry().body.h-2-modelPickerControlRows)
	first := max(0, picker.model-rows+1)
	return first, min(len(picker.options), first+rows)
}

type modelPickerEffort struct {
	index int
	x     int
	width int
	text  string
}

func (m model) modelPickerEfforts() []modelPickerEffort {
	s := m.theme()

	picker := m.modelPicker
	options := picker.options[picker.model].SupportedEfforts
	const prefix = "Reasoning "
	const leftInset = 2

	// Keep the selected effort visible even if its model offers many levels.
	start, width := picker.effort, lipgloss.Width(oneLine(options[picker.effort].Effort))+1
	for start > 0 {
		next := lipgloss.Width(oneLine(options[start-1].Effort)) + 1
		if width+next > m.width-4-len(prefix) {
			break
		}
		start--
		width += next
	}

	var choices []modelPickerEffort
	x := leftInset + len(prefix)
	for index := start; index < len(options); index++ {
		label := oneLine(options[index].Effort)
		width := lipgloss.Width(label)
		if x+width > m.width-leftInset {
			break
		}

		if picker.effort == index {
			label = s.bold.Reverse(true).Render(label)
		}

		choices = append(choices, modelPickerEffort{index: index, x: x, width: width, text: label})
		x += width + 1
	}

	return choices
}

func (m model) clickModelPicker(x, y int) (tea.Model, tea.Cmd) {
	picker := m.modelPicker
	if picker.loading || picker.saving || len(picker.options) == 0 || x < 2 || x >= m.width-2 {
		return m, nil
	}

	row := y - m.geometry().body.y - 1
	if row == 2 {
		for _, effort := range m.modelPickerEfforts() {
			if x >= effort.x && x < effort.x+effort.width {
				picker.effort = effort.index
				break
			}
		}
	}

	if row >= modelPickerControlRows && y < m.height-2 {
		first, last := m.modelPickerVisible()
		index := first + row - modelPickerControlRows
		if index < last {
			picker.selectModel(index)
		}
	}

	return m, nil
}
