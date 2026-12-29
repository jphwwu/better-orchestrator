package tui

import (
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

type interruptConfirmation struct {
	session string
	target  core.MessageTarget
	text    string
}

func (m *model) askInterrupt(worker core.Worker) {
	target, ok := m.checkedDraft(worker.ID, core.DeliveryInterrupt)
	if !ok {
		return
	}
	m.closeConfirmation = &closeConfirmation{
		workerID: worker.ID, name: worker.DisplayName(),
		interrupt: &interruptConfirmation{session: m.current, target: target, text: string(m.drafts[worker.ID].text)},
	}
}

func (m model) interruptStillApplies(dialog *interruptConfirmation) bool {
	if !m.hasSelectedWorker() || dialog.session != m.current {
		return false
	}
	w := m.data.Workers[m.selected]
	return dialog.target == m.messageTarget(w) && w.InterruptUnavailable == "" &&
		m.messageUnavailable(w) == "" && dialog.text == string(m.drafts[w.ID].text)
}

func (m *model) confirmInterrupt(dialog *interruptConfirmation) tea.Cmd {
	m.closeConfirmation = nil
	if !m.interruptStillApplies(dialog) {
		m.attentionNotice = "Target changed · Nothing interrupted or sent"
		return nil
	}
	return m.sendDraft(dialog.target.WorkerID, core.DeliveryInterrupt)
}

func (m model) interruptLines(width int) []string {
	dialog := m.closeConfirmation.interrupt
	s := m.theme()
	if !m.interruptStillApplies(dialog) {
		return wrapStyled("Target changed. Nothing will be sent. Esc goes back.", width, s.warning)
	}
	w := m.data.Workers[m.selected]
	lines := []string{s.bold.Render(m.messageRecipient(w, width))}
	lines = append(lines, s.text.Render(ansi.Truncate(oneLine(w.DisplayName())+" · "+oneLine(w.ID), width, "…")))
	lines = append(lines, wrapStyled("Stop "+oneLine(dialog.target.Active)+" and start your message ahead of queued requests?", width, s.text)...)
	lines = append(lines, wrapStyled("The stopped request is canceled without a WIP commit, check or review. The worker may lose session context.", width, s.warning)...)
	lines = append(lines, "", s.text.Render(ansi.Truncate("You › "+oneLine(dialog.text), width, "…")))
	return append(lines, wrapStyled("Enter interrupts and sends. Esc keeps the draft and the running request.", width, s.muted)...)
}
