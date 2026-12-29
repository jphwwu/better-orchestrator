package tui

import (
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// keyHelp is the view that lists every key. It replaces the main screen's
// body until Esc, and its entries are buttons.
type keyHelp struct {
	offset int
}

// helpEntry is one line of the help: the keys, what they do, and the action a
// click on the line runs. An entry without an action is a key that only works
// inside a dialog, so it is text.
type helpEntry struct {
	keys   []string
	label  string
	action string
	// inbox replaces the label in a help opened from the Inbox, where the key
	// does something narrower than on the main screen.
	inbox string
	// mainOnly marks a key without a button that the Inbox reads differently.
	mainOnly bool
}

type helpGroup struct {
	title   string
	entries []helpEntry
}

// helpLine is a rendered line and the action its click runs.
type helpLine struct {
	text   string
	action string
}

// keyActionNames maps every main-screen key string to its action, built from
// the key maps so that a key added there reaches the help's buttons.
var keyActionNames = func() map[string]string {
	names := make(map[string]string, len(mainKeyActions)+len(earlyKeyActions))
	for key, action := range mainKeyActions {
		names[key] = action
	}
	for keyType, action := range earlyKeyActions {
		names[tea.KeyMsg{Type: keyType}.String()] = action
	}

	return names
}()

// bound is an entry whose click runs the action of its first key.
func bound(label string, keys ...string) helpEntry {
	return helpEntry{keys: keys, label: label, action: keyActionNames[keys[0]]}
}

// typed is an entry for keys that only a dialog reads.
func typed(label string, keys ...string) helpEntry {
	return helpEntry{keys: keys, label: label}
}

func helpGroups() []helpGroup {
	return []helpGroup{
		{"Workers", []helpEntry{
			bound("Select a worker", "up", "down"),
			bound("Next item that needs you", "f3"),
			{keys: []string{"f4"}, label: "Review the pending approval or question of the selected worker", action: keyActionNames["f4"],
				inbox: "Review the pending approval or question: in the Inbox the first card, not necessarily the selected worker's"},
			bound("Oldest pending approval, in any session", "f5"),
			bound("Cancel the worker's work, after asking", "ctrl+k"),
			bound("Retry a failed request", "ctrl+r"),
			bound("Change the model, or restart a working one: that cancels it, after asking. Also restarts a failed request", "f8"),
			bound("Rename the worker", "f7"),
			{keys: []string{"f1"}, label: "Close the worker or section", action: keyActionNames["f1"],
				inbox: "Close the worker or section: the Inbox closes workers only"},
			bound("Close all failed workers of the section or tab", "ctrl+x"),
			bound("Close all finished workers of the section or tab", "alt+x"),
			bound("Clean up the worktree", "f6"),
			bound("Changes in the worktree (main screen or Inbox)", "f10"),
			bound("Change how workers are grouped", "f2"),
			bound("Fold or unfold a section or refuted findings", "ctrl+g"),
			bound("Dismiss a finding of the latest review", "alt+d"),
			{keys: []string{"left", "right"}, label: "Fold or unfold the focused section header", action: "section-toggle"},
		}},
		{"Conversation", []helpEntry{
			{keys: []string{"enter"}, label: "Queues behind the running request; an idle worker gets the message at once", action: "send"},
			bound("Stops the running request, then starts your message (interrupt and send) after confirmation", "ctrl+b", "alt+i"),
			bound("Keeps the running request and adds your message (send now)", "ctrl+s", "alt+n"),
			typed("Insert a line break in your message", "ctrl+j"),
			typed("Delete the word before the cursor (Option+Backspace)", "alt+backspace"),
			{keys: []string{"ctrl+u"}, label: "Delete all text before the cursor while a message is typed (Command+Backspace)", mainOnly: true},
			bound("Scroll", "ctrl+u", "ctrl+d"),
			bound("Scroll a page", "pgup", "pgdown"),
			bound("Details of the worker", "ctrl+e"),
			bound("Rendered or raw text; raw includes full errors", "ctrl+t"),
			bound("Copy the worker's last reply as plain text", "ctrl+w"),
			bound("Previous or next history entry", "ctrl+p", "ctrl+n"),
			bound("The same, from the keyboard of a laptop", "alt+up", "alt+down"),
			bound("Expand or collapse the selected history entry", "ctrl+o"),
			bound("The same", "alt+enter"),
			bound("Expand or collapse the prompt", "alt+1"),
			bound("Expand or collapse the request history", "alt+2"),
			bound("Expand or collapse the provider reasoning summary", "alt+3"),
			bound("Expand or collapse the reply", "alt+4"),
		}},
		{"Sessions and the app", []helpEntry{
			bound("Switch the main screen between compact and chat", "alt+v"),
			bound("Inbox: what needs you first, workers as a table", "ctrl+l"),
			bound("Next or previous session", "tab", "shift+tab"),
			bound("Archived workers", "ctrl+y", "f11"),
			bound("Account quotas: what is left of every plan and balance", "ctrl+a"),
			bound("This folder only, or all repositories", "f12"),
			bound("Preferences", "f9"),
			bound("Mouse capture off to select text, and on again", "ctrl+q"),
			{keys: []string{"?"}, label: "This list, when the message is empty", action: "help"},
			bound("Open this list while typing or inspecting a decision", "alt+h"),
			bound("Quit, workers keep running", "ctrl+c"),
		}},
		{"Approval review", []helpEntry{
			typed("Allow once", "a"),
			typed("Allow for this worker", "w"),
			typed("Trust repository commands", "r"),
			typed("Deny", "d"),
			typed("Back to the conversation", "esc"),
		}},
		{"Inbox", []helpEntry{
			typed("Opens the first card, whichever worker is selected: review or answer it in its dialog, or restart a stalled worker with another model", "f4"),
			typed("Inspect a question, approval or unread result for the selected worker", "alt+r"),
			typed("Select a worker, a section header or a Claude subagent; its conversation or history shows below", "up", "down"),
			typed("Fold or unfold a section, as on the main screen; Left and Right while a header is selected", "ctrl+g", "left", "right"),
			typed("All workers, or only active & unread: running, awaiting a decision, or with an unread result", "ctrl+f"),
			typed("Back to the main screen", "ctrl+l"),
		}},
		{"Quotas", []helpEntry{
			typed("Read again (a source read in the last five minutes is not asked again)", "r"),
			typed("Close", "esc", "ctrl+a"),
		}},
		{"Worktree changes", []helpEntry{
			typed("Refresh", "r"),
			typed("Select the GitHub pull request", "p"),
			typed("Test the source of a test run", "enter"),
			typed("Close", "esc", "f10"),
		}},
		{"Preferences dialog", []helpEntry{
			typed("Switch the theme", "up", "down"),
			typed("Cycle the auto-close delay of finished workers", "tab"),
			typed("Turn macOS notifications on or off", "ctrl+n"),
			typed("Turn worker sounds on or off", "ctrl+s"),
			typed("Cycle how many heavy commands run at once (1 to 8)", "ctrl+t"),
			typed("Save", "enter"),
			typed("Cancel", "esc"),
		}},
		{"Questions and dialogs", []helpEntry{
			typed("Inspect the decision's request check and test evidence", "f6"),
			typed("Inspect the decision worker's worktree diff", "f10"),
			typed("Confirm", "enter"),
			typed("Back", "esc"),
			typed("Select an answer of a multiple choice", "space"),
			typed("Decline a question", "ctrl+x"),
			typed("Choose in a list, a picker or a theme", "up", "down"),
			typed("Switch between the fields of the model picker", "left", "right"),
			typed("Restart the working request now, in the model picker; a confirmation names the cancel", "ctrl+r"),
			typed("Next field of the rename dialog", "tab"),
			typed("Remove the worktree, in the cleanup review", "r"),
			typed("Clear a text field", "ctrl+u"),
		}},
	}
}

// helpGroupsShown is the help for the screen it covers: each way to send says
// what it does right now, and a help opened from the Inbox starts with the
// Inbox keys and names the entries that need the main screen. Those entries
// are no buttons, so a click never does what the key cannot. Neither are the
// send entries over a view that takes the keys, or in the demo.
func (m model) helpGroupsShown() []helpGroup {
	// A dialog or the worktree changes under the help read the keys first.
	covered := m.question != nil || m.review != nil || m.decisionInspecting() || m.changes != nil
	inbox := m.inboxShown() && !covered
	compact := m.compactShown() && !covered
	enter, now, interrupt := m.helpSendStates(covered)
	states := map[string]string{"send": enter, "send-now": now, "interrupt-send": interrupt}

	groups := helpGroups()
	for _, group := range groups {
		for index := range group.entries {
			entry := &group.entries[index]
			if inbox {
				switch {
				case entry.mainOnly, entry.action != "" && !inboxReads(entry.keys[0]):
					entry.label = "Needs the main screen (" + m.keys.ctrl("L") + "): " + entry.label
					entry.action = ""
				case entry.inbox != "":
					entry.label = entry.inbox
				}
			}
			if state, ok := states[entry.action]; ok {
				entry.label += "\nNow: " + state
				if compact || covered || m.demo != nil {
					entry.action = ""
				}
			}
			if compact {
				switch entry.action {
				case "group-prev", "group-next", "toggle-group", "toggle-raw":
					entry.label = "In chat: " + entry.label
					entry.action = ""
				case "pgup", "pgdown":
					entry.label = "Page through the worker list"
				}
			}
		}
	}

	if inbox {
		first := slices.IndexFunc(groups, func(group helpGroup) bool { return group.title == "Inbox" })
		own := groups[first]
		groups = slices.Insert(slices.Delete(groups, first, first+1), 0, own)
	}

	return groups
}

// inboxReads reports whether a key of a help button does its work in the
// Inbox: an Inbox key, a key of every view, or one handled before the screens.
func inboxReads(key string) bool {
	if _, ok := inboxKeyActions[key]; ok {
		return true
	}
	for keyType := range earlyKeyActions {
		if (tea.KeyMsg{Type: keyType}).String() == key {
			return true
		}
	}

	return key == "enter" || key == "?" || key == "alt+h" || key == "ctrl+q"
}

// helpSendStates says what Enter, Send now and Interrupt & send do with the
// selected worker right now, in the order of the checks the keys run. The
// common states stay short enough for one line at 50 columns, so the rows do
// not move under the pointer when a worker finishes.
func (m model) helpSendStates(covered bool) (enter, now, interrupt string) {
	all := func(state string) (string, string, string) { return state, state, state }
	switch {
	case m.demo != nil:
		// The demo sends nothing, whatever the sample worker is doing.
		return all("locked, demo mode")
	case covered:
		return all("locked, close this view")
	case m.compactShown():
		return all("locked, open chat with " + m.keys.alt("V"))
	case !m.hasSelectedWorker():
		return all("no worker selected")
	case m.decisionExpired != "":
		return all("locked, Esc the notice")
	}

	worker := deliveryOptions(m.data.Workers[m.selected])
	draft := m.drafts[worker.ID]
	_, canceling := m.cancellations[worker.ID]
	switch {
	case m.closingWorkers[worker.ID]:
		return all("locked, worker closing")
	case draft.pending:
		return all("locked, still sending")
	case m.messageUnavailable(worker) != "":
		return all("locked, " + m.messageUnavailable(worker))
	case draft.unconfirmedText():
		return all("locked, check history")
	case canceling && draft.submission == nil:
		return "sends after the cancel", "locked while canceling", "locked while canceling"
	case canceling:
		return all("locked while canceling")
	case !knownStatus(worker.Status):
		return "queues, status unknown", "locked, status unknown", "locked, status unknown"
	case !m.busyWorker(worker):
		return "sends at once (idle)", "locked (idle)", "locked (idle)"
	}

	enter, now, interrupt = "queues", "available", "available"
	if reason := worker.SendNowUnavailable; reason != "" {
		now = "locked: " + oneLine(reason)
	}
	if reason := worker.InterruptUnavailable; reason != "" {
		interrupt = "locked: " + oneLine(reason)
	}

	return enter, now, interrupt
}

// helpMayOpen tells whether a "?" opens the help: not when it is pasted, and
// not when it is the start or part of a message.
func (m model) helpMayOpen(msg tea.KeyMsg) bool {
	if msg.Paste || m.changes != nil || m.cleanup != nil || m.question != nil || m.review != nil {
		return false
	}
	if m.compactShown() || !m.hasSelectedWorker() {
		return true
	}

	return len(m.drafts[m.data.Workers[m.selected].ID].text) == 0
}

func (m *model) openHelp() {
	m.help = &keyHelp{}
}

// helpLines wraps descriptions, including their clickable continuation lines.
func (m model) helpLines(width int) []helpLine {
	s := m.theme()
	groups := m.helpGroupsShown()

	column := 0
	for _, group := range groups {
		for _, entry := range group.entries {
			column = max(column, lipgloss.Width(m.keys.showAll(entry.keys)))
		}
	}

	var lines []helpLine
	for index, group := range groups {
		if index > 0 {
			lines = append(lines, helpLine{})
		}

		lines = append(lines, helpLine{text: s.bold.Render(group.title)})
		for _, entry := range group.entries {
			shown := m.keys.showAll(entry.keys)
			padding := strings.Repeat(" ", column-lipgloss.Width(shown)+2)
			prefix := "  " + s.accent.Render(shown) + padding
			indent := lipgloss.Width(prefix)
			if indent >= width/2 {
				lines = append(lines, helpLine{text: ansi.Truncate(prefix, max(1, width), "…"), action: entry.action})
				prefix, indent = "  ", 2
			}
			for _, label := range strings.Split(ansi.Wrap(entry.label, max(1, width-indent), ""), "\n") {
				lines = append(lines, helpLine{text: prefix + s.muted.Render(label), action: entry.action})
				prefix = strings.Repeat(" ", indent)
			}
		}
	}

	return lines
}

func (m model) helpBody() []string {
	lines := m.helpLines(m.reviewWidth())
	texts := make([]string, len(lines))
	for index, line := range lines {
		texts[index] = line.text
	}

	return m.visible(texts, m.help.offset)
}

func (m *model) scrollHelp(delta int) {
	last := max(0, len(m.helpLines(m.reviewWidth()))-m.reviewHeight())
	// A wider window or a shorter help can leave the offset past the end.
	m.help.offset = min(max(0, min(m.help.offset, last)+delta), last)
}

func (m model) helpKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m, tea.Quit
	case "esc", "?", "alt+h":
		m.help = nil
	case "up":
		m.scrollHelp(-1)
	case "down":
		m.scrollHelp(1)
	case "pgup", "ctrl+u":
		m.scrollHelp(-m.reviewHeight())
	case "pgdown", "ctrl+d":
		m.scrollHelp(m.reviewHeight())
	}

	return m, nil
}

// helpAction runs a footer or entry click while the help is open. A key's
// action closes the help first, so the key does what it does on the screen.
func (m model) helpAction(action string) (tea.Model, tea.Cmd) {
	switch action {
	case "quit":
		return m, tea.Quit
	case "esc", "help":
		m.help = nil
	case "pgup":
		m.scrollHelp(-m.reviewHeight())
	case "pgdown":
		m.scrollHelp(m.reviewHeight())
	case "":
	default:
		m.help = nil
		if m.inboxShown() && m.question == nil && m.review == nil {
			switch action {
			case "review":
				action = "inbox-review"
			case "up", "down":
				action = "inbox-" + action
			}
		}
		return m.trigger(action)
	}

	return m, nil
}

func (m model) clickHelp(y int) (tea.Model, tea.Cmd) {
	lines := m.helpLines(m.reviewWidth())
	offset := min(m.help.offset, max(0, len(lines)-m.reviewHeight()))
	index := offset + y - m.geometry().body.y - 1
	if index >= offset && index < min(len(lines), offset+m.reviewHeight()) {
		return m.helpAction(lines[index].action)
	}

	return m, nil
}
