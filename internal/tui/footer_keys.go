package tui

import "slices"

// footerKeyLimit is how many keys the main screen's footer shows next to "?".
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

// mainFooterButtons is the footer of the main screen: the keys that matter for
// the selected worker's state, at most footerKeyLimit of them, and "?" pinned
// at the right edge. Every other key still works; the key help lists them.
func (m model) mainFooterButtons() []button {
	candidates := m.footerCandidates()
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

	return append(candidates, m.helpButton())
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

		buttons = append(buttons, m.attentionIfNeeded()...)
		return append(buttons, m.prefsButton())
	}

	worker := m.data.Workers[m.selected]
	var buttons []button

	_, approvalWaiting := m.selectedApproval()
	_, questionWaiting := m.selectedQuestion()
	if approvalWaiting || questionWaiting {
		buttons = append(buttons, button{key: "F4", label: "review", action: "review", compact: m.isNarrow()})
	}
	if _, _, failed := m.selectedFailedWorker(); failed {
		buttons = append(buttons,
			button{key: m.keys.ctrl("R"), label: "retry", action: "retry", compact: m.isNarrow()},
			button{key: "F8", label: "restart", action: "model-picker", compact: m.isNarrow()})
	}
	if m.busyWorker(worker) {
		buttons = append(buttons, m.cancelButton())
	}

	if m.settingsError != nil {
		buttons = append(buttons, m.prefsButton())
	}

	buttons = append(buttons, m.attentionIfNeeded()...)
	if worker.Worktree != nil {
		buttons = append(buttons, button{key: "F10", label: "changes", action: "changes", compact: m.isNarrow()})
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
