package tui

import (
	"path/filepath"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

// Preserve the single-line input in the stacked Inbox and short terminals.
func (m model) fullComposer() bool {
	return !m.inboxShown() && !m.isNarrow() && m.height >= 18
}

func messageRecipient(w core.Worker, width int) string {
	id := []rune(oneLine(strings.TrimPrefix(w.ID, "worker_")))
	agent := oneLine(w.Runtime.Label())
	prefix := "To " + string(id[:min(8, len(id))]) + " · " + agent
	role := " · " + oneLine(w.Role)
	context := oneLine(filepath.Base(w.Repository))
	if model := shortModelName(w).text; model != defaultModelSetting && lipgloss.Width(prefix+" "+model+role+" · "+context) <= width {
		prefix += " " + model
	}
	return ansi.Truncate(prefix+role+" · "+context, width, "…")
}

func (m model) deliveryHint(w core.Worker, width int) string {
	if reason := m.messageUnavailable(w); reason != "" {
		return reason
	}
	if d := m.drafts[w.ID]; d.pending {
		return "Waiting for a receipt"
	} else if d.unconfirmedText() {
		return "Check history before editing to resend"
	}
	if _, pending := m.cancellations[w.ID]; pending {
		return "Enter sends after cancellation"
	}
	if !knownStatus(w.Status) {
		return "Unknown worker status · Enter queues"
	}
	if !m.busyWorker(w) {
		return "Enter to send a follow-up"
	}
	w = deliveryOptions(w)
	full, short := "Enter queues", "Enter queue"
	if w.SendNowUnavailable == "" {
		full += " · " + m.keys.ctrl("S") + " sends now"
		short += "  " + m.keys.ctrl("S") + " now"
	}
	if w.InterruptUnavailable == "" {
		full += " · " + m.keys.ctrl("B") + " interrupts and sends"
		short += "  " + m.keys.ctrl("B") + " stop+send"
	}
	if lipgloss.Width(full) <= width {
		return full
	}
	return short
}

func (m model) composer(width int) string {
	s := m.theme()
	w := m.data.Workers[m.selected]
	d := m.drafts[w.ID]
	var lines []string
	if m.fullComposer() {
		lines = append(lines, s.accent.Render(messageRecipient(w, width)), s.muted.Render(m.deliveryHint(w, width)))
	}
	label := s.accent.Render("› ")
	if _, pending := m.cancellations[w.ID]; pending {
		label = s.warning.Render("Canceling › ")
	} else if d.pending {
		label = s.muted.Render("Sending › ")
		if d.submission != nil && d.submission.input.Delivery == core.DeliveryNow {
			label = s.muted.Render("Sending now › ")
		}
	}
	if len(d.text) == 0 {
		hint := "Message this worker · " + m.keys.ctrl("J") + " new line"
		if !m.fullComposer() {
			hint = "Message this worker · " + m.deliveryHint(w, width)
		} else if m.workerHasCancelableWork(w.ID) {
			hint += " · " + m.keys.spelledCtrl("K") + " cancels this worker"
		}
		if reason := m.messageUnavailable(w); reason != "" {
			if m.fullComposer() {
				lines = append(lines, "")
			} else {
				lines = append(lines, s.warning.Render(reason))
			}
		} else {
			lines = append(lines, label+s.cursor.Render(" ")+s.muted.Render(hint))
		}
	} else if reason := m.messageUnavailable(w); reason != "" && !m.fullComposer() {
		lines = append(lines, s.warning.Render(reason))
	} else {
		lines = append(lines, d.messageLines(s, label, width, m.fullComposer())...)
	}
	if d.notice != "" {
		style := s.muted
		if d.submission != nil {
			style = s.warning
		}
		lines = append(lines, style.Render(oneLine(d.notice)))
	}
	if d.err != nil {
		lines = append(lines, s.failure.Render(oneLine(d.err.Error())))
	}
	for i, line := range lines {
		lines[i] = ansi.Truncate(line, width, "…")
	}
	return strings.Join(lines, "\n")
}

// Keep the cursor line visible and show one adjacent line when possible.
// Other fields use inputText directly and remain single-line.
func (d draft) messageLines(s *theme, label string, width int, adjacent bool) []string {
	before, after := string(d.text[:d.cursor]), string(d.text[d.cursor:])
	lastBreak := strings.LastIndexByte(before, '\n')
	left := before[lastBreak+1:]
	right, below, next := strings.Cut(after, "\n")
	d.text, d.cursor = []rune(left+right), len([]rune(left))
	line := label + d.inputText(s, max(1, width-lipgloss.Width(label)-1))
	if adjacent && lastBreak >= 0 {
		above := before[:lastBreak]
		return []string{s.muted.Render("  " + above[strings.LastIndexByte(above, '\n')+1:]), line}
	}
	if adjacent && next {
		nextLine, _, _ := strings.Cut(below, "\n")
		return []string{line, s.muted.Render("  " + nextLine)}
	}
	return []string{line}
}
