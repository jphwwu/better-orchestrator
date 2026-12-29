package tui

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

type draft struct {
	text    []rune
	cursor  int
	pending bool
	err     error

	target *core.MessageTarget
	// A submission that outlives pending has an unknown outcome.
	submission *draftSubmission
	edited     bool
	notice     string
}

type draftSubmission struct {
	sessionID string
	input     core.SubmitInput
	client    *local.Client
}

type submittedMessage struct {
	submission *draftSubmission
	receipt    core.Receipt
	err        error
}

const sendNowUnknownNotice = "Send now unknown · Check history before resending"

func (m *model) editDraft(key tea.KeyMsg) tea.Cmd {
	if m.decisionExpired != "" || m.composerPaused || m.blurred || m.err != nil || m.discoverErr != nil || !m.hasSelectedWorker() {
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
		if strings.TrimSpace(string(draft.text)) == "" {
			return nil
		}

		if cancelPending {
			// Keep an ambiguous draft available for review while cancellation
			// runs, without scheduling it to send after the cancellation.
			if draft.submission != nil {
				return nil
			}
			cancellation.sendAfter = true
			m.cancellations[workerID] = cancellation
			return nil
		}

		return m.sendDraft(workerID, "")
	default:
		if key.Type == tea.KeyCtrlJ {
			key = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'\n'}}
		}
		draft.editField(key, true)
		if len(draft.text) == 0 {
			draft.target = nil
		} else if draft.target == nil {
			target := m.messageTarget(m.data.Workers[m.selected])
			draft.target = &target
		}
		if draft.submission != nil {
			draft.edited = draft.edited || string(draft.text) != draft.submission.input.Task
		} else {
			draft.notice = ""
		}
		m.drafts[workerID] = draft
		return nil
	}
}

func (d draft) unconfirmedText() bool {
	return d.submission != nil && !d.pending && string(d.text) == d.submission.input.Task
}

// The incremental summary already identifies the running request. Waiting
// for its task and reply would drop Enter just after a selection change.
func (m model) messageTarget(w core.Worker) core.MessageTarget {
	active, _ := m.runningRequest(w)
	return w.MessageTarget(active.RequestID)
}

// The runtime reports its own restrictions. A queued or stopping worker
// and a run budget can restrict the choices further.
func deliveryOptions(w core.Worker) core.Worker {
	switch {
	case w.Status == "canceling" || w.Status == "queued":
		w.SendNowUnavailable, w.InterruptUnavailable = "no running turn", "no running turn"
	case w.RunBudget != nil:
		w.SendNowUnavailable = "run budget requires a separate request"
	}
	return w
}

func (m model) messageUnavailable(w core.Worker) string {
	switch {
	case m.blurred:
		return "Focus this terminal to send"
	case m.composerPaused:
		return "Selection changed · Esc to resume"
	case m.err != nil || m.discoverErr != nil || m.current == "" || !m.discovered:
		return "Session unavailable"
	case m.archive != nil || w.Closed || w.Status == "closed":
		return "Archived worker · read only"
	case m.closingWorkers[w.ID] || w.Status == "closing":
		return "Worker closing"
	case w.WorktreeRemoved || w.WorktreeHandedTo != "":
		return "Worktree no longer available"
	case w.StartupPending || w.StartupFailed:
		return "Worker not ready"
	case w.ReviewOf != "":
		return "Reviewer accepts only its assigned review"
	}
	return ""
}

// Check the worker and the effect again on every path, including a footer
// click, a deferred send after cancel and Enter in the interrupt dialog.
func (m *model) checkedDraft(workerID string, delivery core.DeliveryMode) (core.MessageTarget, bool) {
	var none core.MessageTarget
	if m.decisionExpired != "" || !m.hasSelectedWorker() || m.data.Workers[m.selected].ID != workerID {
		return none, false
	}
	w := m.data.Workers[m.selected]
	d := m.drafts[workerID]
	if d.pending || strings.TrimSpace(string(d.text)) == "" {
		return none, false
	}
	if reason := m.messageUnavailable(w); reason != "" {
		m.attentionNotice = reason
		return none, false
	}
	if _, pending := m.cancellations[workerID]; pending {
		m.attentionNotice = "The worker is being canceled · Enter sends the message after that"
		return none, false
	}
	if d.unconfirmedText() {
		m.attentionNotice = "Outcome unknown · Check history and edit the message before sending again"
		return none, false
	}
	target := m.messageTarget(w)
	if d.target != nil && *d.target != target {
		d.target = &target
		m.drafts[workerID] = d
		m.attentionNotice = "Target changed · Check the worker and delivery again · Draft kept"
		return none, false
	}
	if m.demo != nil {
		m.attentionNotice = demoActionNotice
		return none, false
	}
	if delivery != "" {
		if reason := m.turnDeliveryRefusal(deliveryOptions(w), target, delivery); reason != "" {
			m.attentionNotice = reason
			return none, false
		}
	}
	if m.client == nil {
		m.attentionNotice = "Session unavailable · Draft kept"
		return none, false
	}
	return target, true
}

func (m model) turnDeliveryRefusal(w core.Worker, target core.MessageTarget, delivery core.DeliveryMode) string {
	switch {
	case !knownStatus(w.Status):
		return "Delivery unavailable: unknown worker status · Enter queues"
	case w.InterruptUnavailable != "" && delivery == core.DeliveryInterrupt:
		return "Interrupt & send is unavailable: " + oneLine(w.InterruptUnavailable) + " · " + m.otherDeliveries(w, delivery)
	case w.RunBudget != nil && delivery == core.DeliveryNow:
		return "Send now unavailable · " + w.SendNowUnavailable + " · " + m.otherDeliveries(w, delivery)
	case w.SendNowUnavailable != "" && delivery == core.DeliveryNow:
		return "Send now is unavailable: this runtime cannot take a message mid-turn (" + oneLine(w.SendNowUnavailable) + ") · " + m.otherDeliveries(w, delivery)
	case !m.busyWorker(w) || target.Active == "" || w.Status == "canceling" || m.data.Requests[target.Active].WorkerID != w.ID:
		return "No running request to address · Check Enter for a follow-up"
	}
	return ""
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
	draft.editField(key, false)
}

func (draft *draft) editField(key tea.KeyMsg, multiline bool) {
	switch key.Type {
	case tea.KeyRunes, tea.KeySpace:
		if key.Alt {
			return
		}

		text := string(key.Runes)
		if multiline {
			text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
		}
		typed := []rune(strings.Map(func(character rune) rune {
			if multiline && character == '\n' {
				return character
			}
			if unicode.IsSpace(character) {
				return ' '
			}
			if unicode.IsControl(character) {
				return -1
			}
			return character
		}, text))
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
	target, ok := m.checkedDraft(workerID, delivery)
	if !ok {
		return nil
	}
	return m.submitDraft(target, delivery)
}

func (m *model) submitDraft(target core.MessageTarget, delivery core.DeliveryMode) tea.Cmd {
	workerID := target.WorkerID
	draft := m.drafts[workerID]
	text := string(draft.text)
	input := messageInput(workerID, text, delivery)
	input.MessageTarget = &target
	if delivery == core.DeliveryNow {
		input.SubmissionID = "tui-" + rand.Text()
	}
	submission := &draftSubmission{sessionID: m.current, input: input, client: m.client}
	draft.pending, draft.submission = true, submission
	draft.err, draft.edited, draft.notice = nil, false, ""
	m.drafts[workerID] = draft
	m.offset = 0
	m.focusedResult = ""
	m.followGroup = false

	return submission.send(m.ctx)
}

// messageInput is what the TUI submits for a typed message.
func messageInput(workerID, text string, delivery core.DeliveryMode) core.SubmitInput {
	return core.SubmitInput{WorkerID: workerID, Task: text, Delivery: delivery}
}

func (s *draftSubmission) send(parent context.Context) tea.Cmd {
	return func() tea.Msg {
		timeout := 5 * time.Second
		if s.input.Delivery == core.DeliveryNow {
			// The service first finishes handing over a message another
			// sender sent before this one, then has this one's own window.
			// The rest covers the socket dial and recording the receipt.
			timeout = 2*core.SendNowConfirmationWindow + 3*time.Second
		}
		ctx, cancel := context.WithTimeout(parent, timeout)
		defer cancel()

		receipt, err := s.client.Submit(ctx, s.input)
		return submittedMessage{submission: s, receipt: receipt, err: err}
	}
}

func (m *model) finishSubmission(msg submittedMessage) tea.Cmd {
	input := msg.submission.input
	messages := m.messagesFor(msg.submission.sessionID)
	draft := messages.drafts[input.WorkerID]
	if draft.submission != msg.submission || !draft.pending {
		return nil
	}

	draft.pending = false
	receipt := msg.receipt
	valid := msg.err == nil && receipt.WorkerID == input.WorkerID && receipt.RequestID != ""
	switch {
	case local.IsSendNowRefusal(msg.err):
		label := "Message"
		if input.Delivery == core.DeliveryNow {
			label = "Send now"
		}
		draft.err = fmt.Errorf("%s rejected: %w", label, msg.err)
		draft.submission = nil
	case input.Delivery == core.DeliveryNow:
		if valid && receipt.SentIntoRunningRequest && receipt.RequestID == input.MessageTarget.Active && receipt.InterruptedRequestID == "" {
			draft.confirmSendNow(receipt, false)
		} else {
			draft.notice = sendNowUnknownNotice
		}
	case !valid || receipt.SentIntoRunningRequest || receipt.RequestID == input.MessageTarget.Active || receipt.RequestID == input.MessageTarget.Latest ||
		(input.Delivery == core.DeliveryInterrupt && receipt.InterruptedRequestID != input.MessageTarget.Active) ||
		(input.Delivery == "" && receipt.InterruptedRequestID != ""):
		draft.notice = "Outcome unknown · Check history before resending"
	default:
		draft.text, draft.cursor, draft.target, draft.submission = nil, 0, nil, nil
		switch {
		case receipt.ContextLoss != nil:
			draft.notice = "Context lost · Check " + receipt.ContextLoss.ResendRequestID
		case input.Delivery == core.DeliveryInterrupt:
			draft.notice = "Interrupted · New request " + receipt.RequestID
		case input.MessageTarget.Active != "" || input.MessageTarget.Status == "queued":
			draft.notice = "Queued · " + receipt.RequestID
		default:
			draft.notice = "Follow-up accepted · " + receipt.RequestID
		}
	}
	messages.drafts[input.WorkerID] = draft
	if draft.submission != nil && input.Delivery == core.DeliveryNow && msg.submission.sessionID == m.current {
		// The snapshot can precede a lost or inconclusive response.
		m.reconcileSendNow()
	}
	if _, pending := messages.cancellations[input.WorkerID]; pending {
		return m.cancelWork(msg.submission.sessionID, input.WorkerID, msg.submission.client)
	}
	return nil
}

// reconcileSendNow reads the original worker's recorded messages, including
// after its active request changes. Each submission ID identifies one send,
// even when two TUIs submit the same text.
func (m *model) reconcileSendNow() {
	for _, worker := range m.data.Workers {
		draft := m.drafts[worker.ID]
		if draft.pending || draft.submission == nil {
			continue
		}
		input := draft.submission.input
		if input.Delivery != core.DeliveryNow {
			continue
		}
		id := input.MessageTarget.Active
		request := m.data.Requests[id]
		if request.RequestID != id || request.WorkerID != worker.ID || !slices.Contains(worker.RequestIDs, id) {
			continue
		}
		for _, message := range request.SentNow {
			if message.SubmissionID == input.SubmissionID && message.Sender == core.User && message.Text == input.Task {
				draft.confirmSendNow(request.Receipt, message.ConfirmedLate)
				m.drafts[worker.ID] = draft
				break
			}
		}
	}
}

func (draft *draft) confirmSendNow(receipt core.Receipt, late bool) {
	if !draft.edited || draft.unconfirmedText() {
		draft.text, draft.cursor, draft.target = nil, 0, nil
	}
	draft.submission = nil
	draft.notice = "Send now confirmed"
	if late {
		draft.notice += " late"
	}
	draft.notice += " · " + receipt.RequestID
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
