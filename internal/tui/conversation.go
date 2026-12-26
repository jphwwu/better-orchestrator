package tui

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

type draft struct {
	text    []rune
	cursor  int
	pending bool
	err     error
}

type submittedMessage struct {
	workerID string
	err      error
}

func (m *model) editDraft(key tea.KeyMsg) tea.Cmd {
	if len(m.data.Workers) == 0 {
		return nil
	}

	workerID := m.data.Workers[m.selected].ID
	draft := m.drafts[workerID]
	cancellation, cancelPending := m.cancellations[workerID]
	if draft.pending || cancellation.sendAfter || m.closingWorkers[workerID] {
		return nil
	}

	switch key.Type {
	case tea.KeyEnter:
		if m.decisionExpired != "" || strings.TrimSpace(string(draft.text)) == "" {
			return nil
		}

		if cancelPending {
			cancellation.sendAfter = true
			m.cancellations[workerID] = cancellation
			return nil
		}

		return m.sendDraft(workerID, "")
	default:
		draft.editText(key)
		m.drafts[workerID] = draft
		return nil
	}
}

// interruptDraft sends the selected worker's draft with delivery interrupt: the
// running request stops and the message starts at once. For a working worker
// whose runtime ends its session on a stop it sends nothing and says why. An
// idle worker takes the message as a normal send.
func (m *model) interruptDraft() tea.Cmd {
	worker, ok := m.draftToSend()
	if !ok {
		return nil
	}
	if m.refuseForUnknownStatus(worker, "Interrupt & send") {
		return nil
	}
	if m.busyWorker(worker) && worker.InterruptUnavailable != "" {
		m.attentionNotice = "Interrupt & send is unavailable: " + worker.InterruptUnavailable + " · " + m.otherDeliveries(worker, core.DeliveryInterrupt)
		return nil
	}

	return m.sendDraft(worker.ID, core.DeliveryInterrupt)
}

// sendNowDraft sends the selected worker's draft with delivery now: the
// message goes into the running turn, which goes on. For a working worker
// whose runtime cannot take a message mid-turn it sends nothing and says
// why. An idle worker takes the message as a normal send.
func (m *model) sendNowDraft() tea.Cmd {
	worker, ok := m.draftToSend()
	if !ok {
		return nil
	}
	if m.refuseForUnknownStatus(worker, "Send now") {
		return nil
	}
	if m.busyWorker(worker) && worker.SendNowUnavailable != "" {
		m.attentionNotice = "Send now is unavailable: this runtime cannot take a message mid-turn (" + worker.SendNowUnavailable + ") · " +
			m.otherDeliveries(worker, core.DeliveryNow)
		return nil
	}

	return m.sendDraft(worker.ID, core.DeliveryNow)
}

// refuseForUnknownStatus keeps a delivery key from sending to a worker whose
// status this build does not know: it cannot tell whether a turn is running
// that the delivery would stop or change. The draft stays for Enter.
func (m *model) refuseForUnknownStatus(worker core.Worker, delivery string) bool {
	if m.workerState(worker) != stateUnknown {
		return false
	}

	m.attentionNotice = delivery + " is unavailable: unknown worker status · Enter queues"
	return true
}

// draftToSend returns the selected worker whose draft a delivery key sends.
// It reports false when there is nothing to send: no worker, an empty draft,
// a send in flight or a closing worker. While a cancellation is pending it
// also says why: the worker is stopping anyway, and Enter sends the message
// after the cancellation.
func (m *model) draftToSend() (core.Worker, bool) {
	if m.decisionExpired != "" || len(m.data.Workers) == 0 {
		return core.Worker{}, false
	}

	worker := m.data.Workers[m.selected]
	draft := m.drafts[worker.ID]
	if draft.pending || m.closingWorkers[worker.ID] || strings.TrimSpace(string(draft.text)) == "" {
		return core.Worker{}, false
	}
	if _, cancelPending := m.cancellations[worker.ID]; cancelPending {
		m.attentionNotice = "The worker is being canceled · Enter sends the message after that"
		return core.Worker{}, false
	}

	return worker, true
}

// otherDeliveries names the keys that send the draft in a way other than
// refused that the worker's runtime takes. Enter queues it always.
func (m model) otherDeliveries(worker core.Worker, refused core.DeliveryMode) string {
	var keys []string
	if refused != core.DeliveryInterrupt && worker.InterruptUnavailable == "" {
		keys = append(keys, m.keys.ctrl("B")+" interrupts and sends")
	}
	if refused != core.DeliveryNow && worker.SendNowUnavailable == "" {
		keys = append(keys, m.keys.ctrl("S")+" sends now")
	}

	return strings.Join(append(keys, "Enter queues"), " · ")
}

func (draft *draft) editText(key tea.KeyMsg) {
	switch key.Type {
	case tea.KeyRunes, tea.KeySpace:
		if key.Alt {
			return
		}

		typed := []rune(strings.Map(func(character rune) rune {
			if unicode.IsSpace(character) {
				return ' '
			}
			if unicode.IsControl(character) {
				return -1
			}
			return character
		}, string(key.Runes)))
		draft.text = slices.Insert(draft.text, draft.cursor, typed...)
		draft.cursor += len(typed)
	case tea.KeyBackspace:
		if key.Alt {
			draft.deleteWordBeforeCursor()
			return
		}
		if draft.cursor > 0 {
			draft.text = slices.Delete(draft.text, draft.cursor-1, draft.cursor)
			draft.cursor--
		}
	case tea.KeyDelete:
		if draft.cursor < len(draft.text) {
			draft.text = slices.Delete(draft.text, draft.cursor, draft.cursor+1)
		}
	case tea.KeyLeft:
		draft.cursor = max(0, draft.cursor-1)
	case tea.KeyRight:
		draft.cursor = min(len(draft.text), draft.cursor+1)
	case tea.KeyCtrlU:
		// Command+Backspace: terminals send it as the line kill of a shell.
		draft.text = slices.Delete(draft.text, 0, draft.cursor)
		draft.cursor = 0
	case tea.KeyHome:
		draft.cursor = 0
	case tea.KeyEnd:
		draft.cursor = len(draft.text)
	default:
		return
	}
}

// deleteWordBeforeCursor deletes the spaces before the cursor and the word
// before them, as Option+Backspace does in a Mac text field.
func (draft *draft) deleteWordBeforeCursor() {
	start := draft.cursor
	for start > 0 && unicode.IsSpace(draft.text[start-1]) {
		start--
	}
	for start > 0 && !unicode.IsSpace(draft.text[start-1]) {
		start--
	}

	draft.text = slices.Delete(draft.text, start, draft.cursor)
	draft.cursor = start
}

// sendDraft sends the worker's draft; delivery is the mode of the message,
// empty for the default queue.
func (m *model) sendDraft(workerID string, delivery core.DeliveryMode) tea.Cmd {
	draft := m.drafts[workerID]
	text := string(draft.text)
	if strings.TrimSpace(text) == "" {
		return nil
	}

	if m.demo != nil {
		m.attentionNotice = demoActionNotice
		return nil
	}

	draft.pending = true
	draft.err = nil
	m.drafts[workerID] = draft
	if len(m.data.Workers) > 0 && workerID == m.data.Workers[m.selected].ID {
		m.offset = 0
		m.focusedResult = ""
		m.followGroup = false
	}

	return m.submit(workerID, text, delivery)
}

// messageInput is what the TUI submits for a typed message.
func messageInput(workerID, text string, delivery core.DeliveryMode) core.SubmitInput {
	return core.SubmitInput{WorkerID: workerID, Task: text, Delivery: delivery}
}

func (m model) submit(workerID, text string, delivery core.DeliveryMode) tea.Cmd {
	return func() tea.Msg {
		const requestTimeout = 5 * time.Second
		ctx, cancel := context.WithTimeout(m.ctx, requestTimeout)
		defer cancel()

		_, err := m.client.Submit(ctx, messageInput(workerID, text, delivery))
		return submittedMessage{workerID: workerID, err: err}
	}
}

func (m model) composer(width int) string {
	s := m.theme()

	workerID := m.data.Workers[m.selected].ID
	draft := m.drafts[workerID]
	label := s.accent.Render("› ")
	if _, pending := m.cancellations[workerID]; pending {
		label = s.warning.Render("Canceling › ")
	} else if draft.pending {
		label = s.muted.Render("Sending › ")
	}

	text := draft.inputText(s, max(0, width-lipgloss.Width(label)))
	if len(draft.text) == 0 && !draft.pending {
		hint := "Message this worker · Enter to send"
		if m.workerHasCancelableWork(workerID) {
			worker := m.data.Workers[m.selected]
			hint = "Message this worker · Enter queues · " + m.keys.spelledCtrl("K") + " cancels this worker"
			if worker.SendNowUnavailable == "" {
				hint += " · " + m.keys.ctrl("S") + " sends now"
			}
			if worker.InterruptUnavailable == "" {
				hint += " · " + m.keys.ctrl("B") + " interrupts and sends"
			}
		}
		text = s.cursor.Render(" ") + s.muted.Render(hint)
	}
	line := ansi.Truncate(label+text, width, "…")
	if draft.err != nil {
		line += "\n" + s.failure.Render(ansi.Truncate(oneLine(draft.err.Error()), width, "…"))
	}

	return line
}

func (draft draft) inputText(s *theme, width int) string {
	before := string(draft.text[:draft.cursor])
	after := draft.text[draft.cursor:]
	cursor := " "
	if len(after) != 0 {
		cursor, after = string(after[0]), after[1:]
	}
	if draft.pending {
		cursor = s.text.Render(cursor)
	} else {
		cursor = s.cursor.Render(cursor)
	}

	overflow := lipgloss.Width(before) + lipgloss.Width(cursor) - width
	if overflow > 0 {
		before = ansi.TruncateLeft(before, overflow+1, "…")
	}
	return s.text.Render(before) + cursor + s.text.Render(string(after))
}
