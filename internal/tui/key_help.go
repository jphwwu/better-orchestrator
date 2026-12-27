package tui

import (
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
			bound("Review the pending approval or question", "f4"),
			bound("Oldest pending approval, in any session", "f5"),
			bound("Cancel the worker's work, after asking", "ctrl+k"),
			bound("Retry a failed request", "ctrl+r"),
			bound("Change the model, restart a failed request, or restart a working one with another model, which cancels it", "f8"),
			bound("Rename the worker", "f7"),
			bound("Close the worker or section", "f1"),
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
			{keys: []string{"enter"}, label: "Send the message or queue it behind the running request", action: "send"},
			bound("Interrupt and send: stop the running request and start the message at once", "ctrl+b", "alt+i"),
			bound("Send now: the message goes into the running turn, which goes on", "ctrl+s", "alt+n"),
			typed("Delete the word before the cursor (Option+Backspace)", "alt+backspace"),
			typed("Delete all text before the cursor (Command+Backspace)", "ctrl+u"),
			bound("Scroll", "ctrl+u", "ctrl+d"),
			bound("Scroll a page", "pgup", "pgdown"),
			bound("Details of the worker", "ctrl+e"),
			bound("Rendered or raw text", "ctrl+t"),
			bound("Copy the worker's last reply as plain text", "ctrl+w"),
			bound("Previous or next history entry", "ctrl+p", "ctrl+n"),
			bound("The same, from the keyboard of a laptop", "alt+up", "alt+down"),
			bound("Expand or collapse the selected history entry", "ctrl+o"),
			bound("The same", "alt+enter"),
		}},
		{"Sessions and the app", []helpEntry{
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
			typed("Review or answer the first card in its dialog, or restart a stalled worker with another model", "f4"),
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

// helpMayOpen tells whether a "?" opens the help: not when it is pasted, and
// not when it is the start or part of a message.
func (m model) helpMayOpen(msg tea.KeyMsg) bool {
	if msg.Paste || m.changes != nil || m.cleanup != nil || m.question != nil || m.review != nil {
		return false
	}
	if !m.hasSelectedWorker() {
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
	groups := helpGroups()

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
	total := len(m.helpLines(m.reviewWidth()))
	m.help.offset = min(max(0, m.help.offset+delta), max(0, total-m.reviewHeight()))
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
