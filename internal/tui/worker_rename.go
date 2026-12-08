package tui

import (
	"context"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

type renameDialog struct {
	workerID                       string
	originalName, originalRunLabel string
	runLabel                       draft
	editingRunLabel                bool
	draft
}

type renameResult struct {
	dialog *renameDialog
	err    error
}

func (m *model) openRename() {
	if !m.hasSelectedWorker() {
		return
	}

	worker := m.data.Workers[m.selected]
	name := []rune(worker.DisplayName())
	m.rename = &renameDialog{
		workerID:         worker.ID,
		originalName:     string(name),
		originalRunLabel: worker.RunLabel,
		runLabel:         draft{text: []rune(worker.RunLabel), cursor: len([]rune(worker.RunLabel))},
		draft:            draft{text: name, cursor: len(name)},
	}
}

func (m model) renameKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyCtrlC:
		return m.trigger("quit")
	case tea.KeyEsc:
		return m.trigger("esc")
	case tea.KeyTab, tea.KeyShiftTab:
		return m.trigger("rename-field")
	case tea.KeyEnter:
		return m.trigger("save-name")
	}

	if !m.rename.pending {
		field := &m.rename.draft
		if m.rename.editingRunLabel {
			field = &m.rename.runLabel
		}

		if msg.Type == tea.KeyCtrlU {
			field.text, field.cursor = nil, 0
		} else {
			if msg.Paste {
				msg.Runes = []rune(ansi.Strip(string(msg.Runes)))
			}
			field.editText(msg)
		}
	}

	return m, nil
}

func (m model) updateRename(action string) (tea.Model, tea.Cmd) {
	if action == "quit" {
		return m, tea.Quit
	}

	if m.rename.pending {
		return m, nil
	}

	switch action {
	case "esc":
		m.rename = nil
	case "rename-field":
		m.rename.editingRunLabel = !m.rename.editingRunLabel
	case "save-name":
		dialog := m.rename
		dialog.pending, dialog.err = true, nil
		input := dialog.input()

		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(m.ctx, 5*time.Second)
			defer cancel()

			_, err := m.client.RenameWorker(ctx, input)
			return renameResult{dialog: dialog, err: err}
		}
	}

	return m, nil
}

func (d renameDialog) input() core.RenameInput {
	input := core.RenameInput{WorkerID: d.workerID}
	name, label := string(d.text), string(d.runLabel.text)
	if label != d.originalRunLabel {
		input.RunLabel = &label
	}

	if name != d.originalName || input.RunLabel == nil {
		input.Name = &name
	}

	return input
}

func (d renameDialog) lines(s *theme, width, height int, keys keyNotation) []string {
	name, label := s.text.Render(string(d.text)), s.text.Render(string(d.runLabel.text))
	nameHint, runHint := "Name (empty uses repository name)", "Run label (empty removes the label)"
	if d.editingRunLabel {
		runHint = "› " + runHint
		label = d.runLabel.inputText(s, width)
	} else {
		nameHint = "› " + nameHint
		name = d.inputText(s, width)
	}

	if height < 4 {
		hint, field := "Name", &d.draft
		if d.editingRunLabel {
			hint, field = "Run label", &d.runLabel
		}
		prefix := "› " + hint + " "
		lines := []string{s.muted.Render(prefix) + field.inputText(s, max(1, width-len(hint)-3))}
		if d.err != nil {
			lines = append(lines, s.failure.Render(clean(d.err.Error())))
		}
		return lines
	}

	lines := []string{
		s.muted.Render(nameHint),
		name,
		s.muted.Render(runHint),
		label,
		s.muted.Render("Tab switches fields · " + keys.ctrl("U") + " clears a field"),
	}
	if d.err != nil {
		lines = append(lines, wrapStyled(clean(d.err.Error()), width, s.failure)...)
	}

	return lines
}
