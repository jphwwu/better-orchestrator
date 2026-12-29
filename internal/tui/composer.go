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

func (m model) ambiguousWorkerName(w core.Worker) bool {
	for _, other := range m.data.Workers {
		if other.ID != w.ID && other.DisplayName() == w.DisplayName() {
			return true
		}
	}
	return false
}

func (m model) shortWorkerID(w core.Worker) string {
	id := []rune(oneLine(strings.TrimPrefix(w.ID, "worker_")))
	for length := min(8, len(id)); length < len(id); length++ {
		unique := true
		for _, other := range m.data.Workers {
			if other.ID != w.ID && strings.HasPrefix(strings.TrimPrefix(other.ID, "worker_"), string(id[:length])) {
				unique = false
				break
			}
		}
		if unique {
			return string(id[:length])
		}
	}
	return string(id)
}

func (m model) messageRecipient(w core.Worker, width int) string {
	target := "To " + m.shortWorkerID(w)
	if active, ok := m.runningRequest(w); ok && active.RequestID != w.LatestRequestID {
		id := []rune(oneLine(strings.TrimPrefix(active.RequestID, "request_")))
		target += " · active " + string(id[:min(len(id), 8)])
	}
	repo := oneLine(filepath.Base(w.Repository))
	if name := oneLine(w.Name); name != "" && name != repo {
		target += " · " + ansi.Truncate(name, 14, "…")
	}
	fields := []string{repo, oneLine(w.Runtime.Label()), oneLine(w.Role)}
	if tab, ok := m.currentTab(); ok && tab.info.Label != "" && tab.info.Label != repo {
		fields = append(fields, oneLine(tab.info.Label))
	}
	for _, field := range fields {
		if field != "" && lipgloss.Width(target+partSeparator+field) <= width {
			target += partSeparator + field
		}
	}
	return ansi.Truncate(target, width, "…")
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
		if m.drafts[w.ID].submission != nil {
			return "Check history before sending"
		}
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
		lines = append(lines, s.accent.Render(m.messageRecipient(w, width)), s.muted.Render(m.deliveryHint(w, width)))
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
