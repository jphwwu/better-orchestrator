package tui

import (
	"slices"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// footerKeyLimit is how many state keys the first footer row shows.
const footerKeyLimit = 4

func (m model) attentionButton() button {
	label := "attention"
	if m.width <= 50 {
		label = "!"
	}

	return button{key: "F3", label: label, action: "attention", compact: m.isNarrow()}
}

func (m model) helpButton() button {
	return button{key: "?", label: "all keys", action: "help", compact: m.isNarrow()}
}

func (m model) prefsButton() button {
	label := "prefs"
	if m.settingsError != nil {
		label += "!"
	}

	return button{key: "F9", label: label, action: "settings", compact: m.isNarrow()}
}

// secondRowActions are the actions of the fixed second row, so that the first
// row never shows the same key twice.
var secondRowActions = []string{"close-worker", "worker-layout", "attention", "inbox", "fold-section", "help", "toggle-compact"}

// mainKeys is the fixed second row of the main screen and the Inbox.
func (m model) mainKeys() []button {
	closeLabel := "close"
	if !m.hasSelectedWorker() {
		if _, ok := m.focusedSectionForClose(); ok {
			closeLabel = "close section"
		}
	}

	// In the Inbox the key leaves it.
	inboxLabel := "Inbox"
	if m.inboxShown() {
		inboxLabel = "main"
	}

	keys := []button{
		{key: "F1", label: closeLabel, action: "close-worker"},
		{key: "F2", label: "view", action: "worker-layout"},
		{key: "F3", label: "attention", action: "attention"},
		{key: m.keys.ctrl("L"), label: inboxLabel, action: "inbox"},
		{key: m.keys.ctrl("G"), label: "fold", action: "fold-section"},
		{key: "?", label: "all keys", action: "help"},
	}
	if !m.inboxShown() && !m.setupShown() {
		keys = append(keys, m.compactButton())
	}
	// Only Claude Code controls its subagents, so F1 does nothing on one.
	if _, selected := m.selectedClaudeSubagent(); selected {
		return keys[1:]
	}

	return keys
}

// mainKeysPlaced lays out the second row. It uses the widest form that fits:
// padded labels, then tight labels, then only the layout switch keeps its
// label. It never wraps; a key that does not fit at an extreme width is left out.
func (m model) mainKeysPlaced() []placed {
	s := m.theme()
	buttons := m.mainKeys()
	for _, compact := range []bool{false, true} {
		for index := range buttons {
			buttons[index].compact = compact
		}
		if row := s.place(buttons, m.width, false); len(row) == len(buttons) {
			return row
		}
	}

	for index := range buttons {
		if buttons[index].action != "toggle-compact" {
			buttons[index].label = ""
		}
	}

	return s.place(buttons, m.width, false)
}

// withoutMainKeys drops the buttons the second row shows.
func withoutMainKeys(buttons []button) []button {
	return slices.DeleteFunc(slices.Clone(buttons), func(b button) bool {
		return slices.Contains(secondRowActions, b.action)
	})
}

// mainFooterButtons is the first footer row of the main screen: the keys that
// matter for the selected worker's state, at most footerKeyLimit of them,
// without those of the fixed second row.
func (m model) mainFooterButtons() []button {
	candidates := withoutMainKeys(m.footerCandidates())
	limit := footerKeyLimit
	if m.mouseFree {
		// The reminder takes the place of the least useful key.
		limit--
	}
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	if m.mouseFree {
		// Behind the first two keys (review or retry, cancel), ahead of the
		// rest, so that a narrow footer drops the less useful keys first.
		at := min(2, len(candidates))
		candidates = slices.Insert(candidates, at, m.mouseFreeButton())
	}

	return candidates
}

// footerCandidates lists the useful keys for the situation, most useful
// first. Cancel comes before attention so that it stays while the worker has
// work, with an approval waiting too.
func (m model) footerCandidates() []button {
	if !m.hasSelectedWorker() {
		var buttons []button
		if _, ok := m.focusedSectionForClose(); ok {
			buttons = append(buttons, button{key: "F1", label: "close section", action: "close-worker"})
		}

		if m.focusedSection != nil {
			buttons = append(buttons, button{key: "←/→", label: "fold", action: "section-toggle", compact: m.isNarrow()})
		}

		buttons = append(buttons, m.attentionIfNeeded()...)
		return append(buttons, m.prefsButton())
	}

	worker := m.data.Workers[m.selected]
	var buttons []button
	if !m.compactShown() {
		buttons = m.draftDeliveryButtons()
	}

	_, approvalWaiting := m.selectedApproval()
	_, questionWaiting := m.selectedQuestion()
	if approvalWaiting || questionWaiting {
		buttons = append(buttons, button{key: "F4", label: "review", action: "review", compact: m.isNarrow()})
	}
	if _, _, failed := m.selectedFailedWorker(); failed {
		buttons = append(buttons, button{key: m.keys.ctrl("R"), label: "retry", action: "retry", compact: m.isNarrow()})
		if offersModelRestart(worker) {
			buttons = append(buttons, button{key: "F8", label: "restart", action: "model-picker", compact: m.isNarrow()})
		}
	} else if _, working := m.runningRequest(worker); working {
		// Distinct from the restart of a failed request: this one cancels.
		buttons = append(buttons, button{key: "F8", label: "restart on new model", action: "model-picker", compact: m.isNarrow()})
	}
	if m.busyWorker(worker) {
		buttons = append(buttons, m.cancelButton())
	}

	if m.settingsError != nil {
		buttons = append(buttons, m.prefsButton())
	}

	buttons = append(buttons, m.attentionIfNeeded()...)
	if m.showsChangesButton() {
		buttons = append(buttons, m.changesButton())
	}
	// Close comes after changes, which the user reads before removing a
	// failed worker, and is the first key the footer drops when it is full.
	// F1 stays in the key help.
	if _, _, failed := m.selectedFailedWorker(); failed {
		buttons = append(buttons, m.closeWorkerButton())
	}

	if m.hasReply(worker) {
		buttons = append(buttons, button{key: m.keys.ctrl("W"), label: "copy reply", action: "copy-reply", compact: m.isNarrow()})
	}

	return append(buttons,
		button{key: m.keys.ctrl("E"), label: "details", action: "details", compact: m.isNarrow()},
		button{key: "F7", label: "rename", action: "rename", compact: m.isNarrow()},
		m.prefsButton())
}

func (m model) draftDeliveryButtons() []button {
	if !m.hasSelectedWorker() || m.decisionExpired != "" {
		return nil
	}
	worker := deliveryOptions(m.data.Workers[m.selected])
	draft := m.drafts[worker.ID]
	if draft.pending || strings.TrimSpace(string(draft.text)) == "" || m.messageUnavailable(worker) != "" ||
		draft.unconfirmedText() {
		return nil
	}
	send := button{key: "Enter", label: "send", action: "send", compact: true}
	if _, canceling := m.cancellations[worker.ID]; canceling {
		send.label = "send after cancel"
		return []button{send}
	}
	if !knownStatus(worker.Status) {
		send.label = "queue"
		return []button{send}
	}
	if !m.busyWorker(worker) {
		return []button{send}
	}
	send.label = "queue"
	now, interrupt := m.sendNowButton(worker), m.interruptButton(worker)
	now.compact, interrupt.compact = true, true
	if m.isNarrow() && now.key == "" {
		now.label = "no send now"
	}
	if m.isNarrow() && interrupt.key == "" {
		interrupt.label = "no interrupt"
	}
	return []button{send, now, interrupt}
}

// attentionIfNeeded is the attention key when something in any session needs
// the user, and nothing otherwise.
func (m model) attentionIfNeeded() []button {
	if !m.anythingNeedsAttention() {
		return nil
	}

	return []button{m.attentionButton()}
}

func (m model) anythingNeedsAttention() bool {
	for _, tab := range m.sessions {
		if len(m.sessionAttention(tab)) > 0 {
			return true
		}
	}

	return false
}

// interruptButton offers Interrupt & send for a working worker with a
// message to send. For a worker whose runtime ends its session on a stop it
// is shown disabled, without a key; a click says why and names the
// alternatives.
func (m model) interruptButton(worker core.Worker) button {
	if worker.InterruptUnavailable != "" {
		return button{label: "interrupt & send unavailable", action: "interrupt-send", style: m.theme().muted, compact: m.isNarrow()}
	}

	return button{key: m.keys.ctrl("B"), label: "interrupt & send", action: "interrupt-send", compact: m.isNarrow()}
}

// sendNowButton offers Send now for a working worker with a message to send.
// For a worker whose runtime cannot take a message mid-turn it is shown
// disabled, without a key; a click says why and names the alternatives.
func (m model) sendNowButton(worker core.Worker) button {
	if worker.SendNowUnavailable != "" {
		return button{label: "send now unavailable", action: "send-now", style: m.theme().muted, compact: m.isNarrow()}
	}

	return button{key: m.keys.ctrl("S"), label: "send now", action: "send-now", compact: m.isNarrow()}
}
