package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

// The Inbox is the second screen, stacked top to bottom: the cards of what
// needs the user, every worker as one table row, and the selected worker's
// conversation at full width with the message input below it. Typed text
// always goes to the message input. No key on the Inbox answers an approval
// or a question; F4 opens the first card in its dialog, whose keys do.

// inboxKeyActions are the keys of the Inbox. Every other key edits the
// message to the selected worker. The key help lists every one of them, and a
// test keeps them in step.
var inboxKeyActions = map[string]string{
	"ctrl+l": "inbox", "ctrl+f": "inbox-filter", "up": "inbox-up", "down": "inbox-down", "f4": "inbox-review",
	"alt+r": "inbox-selected",
	"pgup":  "pgup", "pgdown": "pgdown", "ctrl+p": "group-prev", "ctrl+n": "group-next", "ctrl+o": "toggle-group",
	"alt+up": "group-prev", "alt+down": "group-next", "alt+enter": "toggle-group",
	"alt+1": "history-prompt", "alt+2": "history-timeline", "alt+3": "history-reasoning", "alt+4": "history-reply",
	"ctrl+t": "toggle-raw", "f5": "oldest", "f7": "rename", "f8": "model-picker", "f9": "settings", "f10": "changes", "f12": "scope",
	"ctrl+r": "retry", "ctrl+x": "close-failed", "alt+x": "close-finished", "ctrl+w": "copy-reply", "ctrl+c": "quit", "tab": "next-session", "shift+tab": "previous-session",
	// The table folds its sections like the main list. left and right only run
	// these while a section header is focused; with a worker selected they move
	// the draft cursor.
	"ctrl+g": "fold", "left": "section-fold", "right": "section-unfold",
	// The message input is the main screen's, so its delivery keys are too.
	"ctrl+b": "interrupt-send", "alt+i": "interrupt-send",
	"ctrl+s": "send-now", "alt+n": "send-now",
}

// needsYouCard is a pending approval or worker question of the current
// session and scope.
type needsYouCard struct {
	kind      attentionKind
	worker    int
	requestID string
	approval  core.Approval
	question  core.Question
	stall     *core.Stall
	arrived   time.Time
}

func (card needsYouCard) id() string {
	switch card.kind {
	case approvalAttention:
		return card.approval.ID
	case stalledAttention:
		return "stalled:" + card.requestID
	}

	return card.question.ID
}

// inboxView is the top of the Inbox, the cards and the worker table, laid
// out for the screen. The conversation fills the rest.
type inboxView struct {
	lines []string
	// rows maps a line of the view to the item its table row shows: a section
	// header, a worker or a Claude subagent. cards maps a line to the card it
	// shows.
	rows  map[int]workerListItem
	cards map[int]needsYouCard
	// filterLine is the line of the table's title, which switches the filter.
	filterLine int
}

func (v *inboxView) add(lines ...string) {
	v.lines = append(v.lines, lines...)
}

// needsYouCards lists the pending approvals, worker questions and stalled
// requests, oldest first. A question without prompts has nothing to answer
// in the dialog. A stalled request leaves when its stall ends.
func (m model) needsYouCards() []needsYouCard {
	var cards []needsYouCard
	for index, worker := range m.data.Workers {
		if request, working := m.runningRequest(worker); working && worker.Stalled != nil {
			cards = append(cards, needsYouCard{kind: stalledAttention, worker: index, requestID: request.RequestID,
				stall: worker.Stalled, arrived: worker.Stalled.Since})
		}
		for _, requestID := range worker.RequestIDs {
			request := m.data.Requests[requestID]
			for _, approval := range request.Approvals {
				if approval.State == "pending" {
					cards = append(cards, needsYouCard{kind: approvalAttention, worker: index, requestID: requestID,
						approval: approval, arrived: approval.RequestedAt})
				}
			}

			for _, question := range request.Questions {
				if question.State == "pending" && len(question.Prompts) != 0 {
					cards = append(cards, needsYouCard{kind: questionAttention, worker: index, requestID: requestID,
						question: question, arrived: question.RequestedAt})
				}
			}
		}
	}

	slices.SortStableFunc(cards, func(a, b needsYouCard) int {
		// Approvals and questions come first, so F4 reaches them first.
		if order := cmp.Compare(boolOrder(a.kind == stalledAttention), boolOrder(b.kind == stalledAttention)); order != 0 {
			return order
		}
		if order := a.arrived.Compare(b.arrived); order != 0 {
			return order
		}
		if order := cmp.Compare(a.kind, b.kind); order != 0 {
			return order
		}
		if order := cmp.Compare(a.approval.Sequence, b.approval.Sequence); order != 0 {
			return order
		}
		return cmp.Compare(a.id(), b.id())
	})

	return cards
}

// inboxShown reports whether the Inbox takes the keys: it is the open screen
// and neither the worktree changes nor the worker details cover it.
func (m model) inboxShown() bool {
	return m.inboxOpen && m.changes == nil && m.detail == nil
}

// showInbox switches between the main screen and the Inbox and saves the
// choice for the next start. Only this TUI's own choice switches its screen;
// the settings that another TUI saves never do, so a running TUI never turns
// into the Inbox while the user types a message.
func (m *model) showInbox(open bool) tea.Cmd {
	if m.inboxOpen == open {
		return nil
	}

	m.inboxOpen = open
	m.detail = nil
	if open {
		m.selectInboxRow()
	}

	return m.saveOwnSwitch(open, func(settings *local.TUISettings, inbox bool) {
		settings.Screen = local.ScreenMain
		if inbox {
			settings.Screen = local.ScreenInbox
		}
	})
}

// ownSettings are the settings this TUI works with, for an edit of one of
// them.
func (m model) ownSettings() local.TUISettings {
	if m.settings != nil {
		return *m.settings
	}

	return local.TUISettings{ContextWarningThreshold: m.contextWarningThreshold()}
}

// saveOwnSwitch saves a switch of this TUI's own, the screen or the Inbox
// filter, as an edit from its other state to on. set writes a state of the
// switch into settings.
func (m *model) saveOwnSwitch(on bool, set func(settings *local.TUISettings, on bool)) tea.Cmd {
	original, revised := m.ownSettings(), m.ownSettings()
	set(&original, !on)
	set(&revised, on)

	return m.queueSettingsEdit(&settingsEdit{original: original, revised: revised})
}

// toggleInboxFilter switches the table between all workers and the active &
// unread ones, and saves the choice for the next start. Like the screen,
// only this TUI's own choice changes its filter.
func (m *model) toggleInboxFilter() tea.Cmd {
	m.inboxNeedsReading = !m.inboxNeedsReading
	m.selectInboxRow()

	return m.saveOwnSwitch(m.inboxNeedsReading, func(settings *local.TUISettings, needsReading bool) {
		settings.InboxFilter = local.InboxAllWorkers
		if needsReading {
			settings.InboxFilter = local.InboxNeedsReading
		}
	})
}

func (m model) inboxKey(key string, msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if key == "?" && m.helpMayOpen(msg) {
		return m.trigger("help")
	}
	if action, ok := inboxKeyActions[key]; ok && (m.focusedSection != nil || (key != "left" && key != "right")) {
		return m.trigger(action)
	}
	if key == "enter" && !m.hasSelectedWorker() {
		// A subagent's history opens at its start.
		if _, ok := m.selectedClaudeSubagent(); ok {
			m.offset = 0
		}

		return m, nil
	}
	if !m.hasSelectedWorker() {
		return m, nil
	}

	cmd := m.editDraft(msg)
	return m, cmd
}

func (m model) inboxAction(action string) (tea.Model, tea.Cmd) {
	switch action {
	case "inbox":
		cmd := m.showInbox(!m.inboxOpen)
		return m, cmd
	case "inbox-filter":
		cmd := m.toggleInboxFilter()
		return m, cmd
	case "inbox-up":
		m.moveInboxSelection(-1)
	case "inbox-down":
		m.moveInboxSelection(1)
	case "inbox-review":
		cmd := m.openFirstCard()
		return m, cmd
	case "inbox-selected":
		if card, result := m.selectedInboxAttention(); card != nil {
			cmd := m.openCard(*card)
			return m, cmd
		} else if result != "" {
			m.focusedResult = result
		}
	}

	return m, nil
}

func (m model) selectedInboxAttention() (card *needsYouCard, resultID string) {
	if !m.hasSelectedWorker() {
		return nil, ""
	}
	for _, card := range m.needsYouCards() {
		if card.worker == m.selected && card.kind != stalledAttention {
			return &card, ""
		}
	}
	worker := m.data.Workers[m.selected]
	for _, item := range slices.Backward(m.workerAttention(m.current, m.data, worker)) {
		if item.kind == failureAttention || item.kind == replyAttention {
			return nil, item.requestID
		}
	}
	return nil, ""
}

// needsReading reports whether a worker belongs in the Inbox's filtered
// table: it has a pending approval or question, a result nobody has read, or
// work under way.
func (m model) needsReading(worker core.Worker) bool {
	if len(m.workerAttention(m.current, m.data, worker)) > 0 {
		return true
	}

	// An unknown status does not say that the worker needs nothing.
	state := m.stateOf(m.current, m.data, worker)
	return state == stateWorking || state == stateUnknown
}

// inboxMatches counts the workers the filter lets through.
func (m model) inboxMatches() int {
	if !m.inboxNeedsReading {
		return len(m.data.Workers)
	}

	count := 0
	for _, worker := range m.data.Workers {
		if m.needsReading(worker) {
			count++
		}
	}

	return count
}

// selectInboxRow selects the first row that needs reading when the filter
// is on and the selected worker does not. A focused header or a selected
// subagent stays selected: the table keeps it in view.
func (m *model) selectInboxRow() {
	if !m.inboxNeedsReading || len(m.data.Workers) == 0 || m.focusedSection != nil || m.selectedNative != "" {
		return
	}
	if m.hasSelectedWorker() && m.needsReading(m.data.Workers[m.selected]) {
		return
	}

	for _, item := range m.inboxItems() {
		if item.selection.kind == workerRow && m.needsReading(m.data.Workers[item.index]) {
			m.selectWorker(item.index)
			return
		}
	}
}

// moveInboxSelection moves the selection through the table's rows, as the
// arrow keys do on the main screen's list.
func (m *model) moveInboxSelection(step int) {
	m.moveSelection(m.inboxItems(), step)
}

// openFirstCard opens the first card in its dialog.
func (m *model) openFirstCard() tea.Cmd {
	if cards := m.needsYouCards(); len(cards) > 0 {
		return m.openCard(cards[0])
	}
	return nil
}

// openCard opens a card in its dialog: the review of an approval, the
// worker question, or for a stalled request the model picker, which offers
// its restart with another model.
func (m *model) openCard(card needsYouCard) tea.Cmd {
	if card.kind != stalledAttention {
		m.rememberDecisionOrigin()
	}
	switch card.kind {
	case approvalAttention:
		m.openApproval(card.worker, card.requestID, card.approval)
		return nil
	case stalledAttention:
		m.selectWorker(card.worker)
		return m.openModelPicker()
	}

	m.selectWorker(card.worker)
	m.openQuestion(card.requestID, card.question.ID)
	return nil
}

const (
	// inboxConversationRows is the least room the Inbox keeps for the
	// conversation: its frame, three lines, the separator and the input.
	inboxConversationRows = 7
	// nextCardRows is the height of a card after the first.
	nextCardRows = 3
	// leastCardRows is the least room for the first card: its frame, one line
	// of the step and the line with its key.
	leastCardRows = 4
	// leastTableRows are the table's title, its headings and one row.
	leastTableRows = 3
	// cutCardLines is the most a card shows of a step that does not fit it.
	cutCardLines = 8
)

// inboxTop lays out the cards and the worker table for the body of the
// screen.
func (m model) inboxTop(width, height int) inboxView {
	s := m.theme()
	view := inboxView{rows: make(map[int]workerListItem), cards: make(map[int]needsYouCard)}

	// The table's lines are laid out once for the height and the drawing.
	layout := m.inboxLayout(m.inboxItems())
	table := m.inboxTableHeight(height, len(layout))
	cards := m.needsYouCards()
	// The pinned failure of the selected worker needs its room in the
	// conversation: the table scrolls within less, down to one row, and leaves
	// the pending decisions at least their line.
	conversation := inboxConversationRows
	failure := m.failureConversationRows(width)
	if failure > 0 {
		conversation = max(conversation, failure)
		table = min(table, max(leastTableRows, height-conversation-min(1, len(cards))))
	} else if len(cards) == 0 && len(layout) > 0 {
		// In a short terminal a section heading can leave just one visible
		// worker. Make room for the heading and three workers if possible.
		const compactTable = 2 + 1 + 3
		table = max(table, min(compactTable, 2+len(layout), height-conversation))
	}
	// The cards take at most about a third of the height too, so the
	// conversation keeps the most room; F4 shows the whole step.
	room := min(height-conversation-table, max(height/3, leastCardRows+2))
	// Even when a wrapped header costs a row, keep the target of F4
	// visible. The conversation can give up a line above its input.
	if failure > 0 || height-table >= inboxConversationRows-1 {
		room = max(room, 1)
	}
	if len(cards) > 0 && room > 0 {
		title := " NEEDS YOU · " + strconv.Itoa(len(cards))
		if room-2 < leastCardRows {
			// Keep the target and action visible even when the preview cannot fit.
			view.cards[0] = cards[0]
			action := s.renderButton(m.cardButton(cards[0]))
			name := fitWorkerName(m.data.Workers[cards[0].worker].DisplayName(),
				width-lipgloss.Width(title)-lipgloss.Width(action)-5)
			view.add(fit(s.warning.Render(title)+" · "+s.bold.Render(name)+" "+action, width))
		} else {
			view.add(s.warning.Render(title))
			room -= 2

			previewRoom := room
			if len(cards) > 1 && room >= leastCardRows+nextCardRows {
				previewRoom -= nextCardRows
			}
			first := m.firstCard(cards, width, previewRoom)
			for _, line := range first {
				view.cards[len(view.lines)] = cards[0]
				view.add(line)
			}
			room -= len(first)

			rest := cards[1:]
			shown := min(len(rest), room/nextCardRows)
			for index, card := range rest[:shown] {
				for _, line := range m.nextCard(card, index+2, len(cards), width) {
					view.cards[len(view.lines)] = card
					view.add(line)
				}
			}
			if shown < len(rest) {
				// Use the separator row for the next card's target and kind.
				card := rest[shown]
				view.cards[len(view.lines)] = card
				view.add(m.cardTitle(card, shown+2, len(cards), width))
			} else {
				view.add("")
			}
		}
	}

	m.addWorkerTable(&view, layout, width, table)
	return view
}

// inboxTableHeight is the height of the worker table: its title, its
// headings and its lines (section headers, workers, the headings of
// the subagents and the subagents, lines in all), at most about a third of the
// body.
func (m model) inboxTableHeight(height, lines int) int {
	if lines == 0 {
		return 1 + len(m.emptyListLines(max(1, m.width-1)))
	}

	return 2 + min(lines, max(1, height/3-2))
}

// inboxTopRows is the number of rows the cards and the table take.
func (m model) inboxTopRows(width, height int) int {
	return len(m.inboxTop(width, height).lines)
}

// firstCard draws the first card within room rows. An approval card shows
// its step exactly as the review does, as much of it as fits, and the key
// that opens the review; a question card shows the question and the key
// that opens it. The card answers nothing itself.
func (m model) firstCard(cards []needsYouCard, width, room int) []string {
	s := m.theme()
	card := cards[0]
	inner := max(1, width-4)

	var step []string
	switch card.kind {
	case approvalAttention:
		step = m.approvalLines(card.approval, m.data.Workers[card.worker].ID, inner)
	case stalledAttention:
		step = wrapStyled(stallSummary(card.stall), inner, s.text)
		step = append(step, s.muted.Render("Wait, cancel with "+m.keys.ctrl("K")+", or restart with another model"))
	default:
		step = wrapStyled(clean(card.question.Prompts[0].Question), inner, s.text)
		if more := len(card.question.Prompts) - 1; more > 0 {
			step = append(step, s.muted.Render(fmt.Sprintf("+%d more %s", more, plural(more, "question"))))
		}
	}

	shown := len(step)
	if shown+3 > room {
		// A cut step leaves the rest of the screen to the table and the
		// conversation; the review shows all of it.
		shown = min(len(step), cutCardLines, max(1, room-3))
		if card.kind == approvalAttention {
			step = clipPurpose(s, step, card.approval, inner, shown)
		}
	}
	body := slices.Clone(step[:shown])
	var hint []string
	if missing := len(step) - shown; missing > 0 {
		hint = append(hint, s.muted.Render(fmt.Sprintf("… %d more %s", missing, plural(missing, "line"))))
	}
	hint = append(hint, s.renderButton(m.cardButton(card)))
	body = append(body, strings.Join(hint, " "))

	return s.framed(m.cardTitle(card, 1, len(cards), width), body, width, len(body)+2, true)
}

// cardButton is the key that opens a card in its dialog.
func (m model) cardButton(card needsYouCard) button {
	label := "answer"
	switch card.kind {
	case approvalAttention:
		label = "review"
	case stalledAttention:
		// Distinct from the restart of a failed request, which F8 runs.
		return button{key: "F4", label: "restart on new model", compact: m.isNarrow()}
	}

	return button{key: "F4", label: label, compact: m.isNarrow()}
}

// cardTitle is "1 of 3 · ◉ api · approval · 2:05", for an approval followed
// by its project. The name gives way first, since the rest says which card
// this is and the project tells same-named workers apart.
func (m model) cardTitle(card needsYouCard, position, total, width int) string {
	s := m.theme()

	lead := ""
	if total > 1 {
		lead = strconv.Itoa(position) + " of " + strconv.Itoa(total) + " · "
		if position > 1 {
			lead += "next · "
		}
	}

	kind := "approval"
	switch card.kind {
	case questionAttention:
		kind = "question"
	case stalledAttention:
		kind = "stalled"
	}
	tail := " · " + kind
	if !card.arrived.IsZero() {
		tail += " · " + formatElapsed(max(0, m.now().Sub(card.arrived)))
	}

	glyph := stateNeedsYou.styled(s) + " "
	room := width - 4 - 2 - lipgloss.Width(lead) - 2 - lipgloss.Width(tail)
	worker := m.data.Workers[card.worker]
	if room < 4 {
		tail = ""
		room = width - 4 - 2 - lipgloss.Width(lead) - 2
	}

	// An approval card names the worker's project, so two workers of the
	// same name stay apart before the review. A long name gives way to it
	// down to leastNameCells; the project keeps up to projectCells, and
	// more where the name leaves room.
	const (
		leastNameCells    = 8
		leastProjectCells = 6
		projectCells      = 24
	)
	project := ""
	if card.kind == approvalAttention && tail != "" {
		project = oneLine(projectLabel(worker))
	}
	least := min(leastProjectCells, lipgloss.Width(project))
	nameRoom := room
	if project != "" {
		reserve := min(lipgloss.Width(project), projectCells, room-3-leastNameCells)
		if reserve >= least {
			nameRoom = room - 3 - reserve
		}
	}
	name := fitWorkerName(worker.DisplayName(), max(1, nameRoom))
	if project != "" {
		if left := room - lipgloss.Width(name) - 3; left >= least {
			tail += " · " + fitWorkerName(project, left)
		}
	}

	return " " + s.muted.Render(lead) + glyph + s.bold.Render(name) + s.muted.Render(tail) + " "
}

// nextCard is a card that comes after the first: one line with what it wants.
func (m model) nextCard(card needsYouCard, position, total, width int) []string {
	s := m.theme()

	summary := ""
	if card.kind == stalledAttention {
		summary = stallSummary(card.stall)
	} else if card.kind == approvalAttention {
		parts := []string{oneLine(card.approval.Kind)}
		for _, text := range []string{card.approval.Command, card.approval.Purpose} {
			if text := oneLine(text); text != "" {
				parts = append(parts, text)
			}
		}
		summary = strings.Join(parts, " · ")
	} else {
		summary = oneLine(card.question.Prompts[0].Question)
	}

	return s.framed(m.cardTitle(card, position, total, width), []string{s.text.Render(summary)}, width, nextCardRows, false)
}

// boolOrder sorts false before true.
func boolOrder(value bool) int {
	if value {
		return 1
	}
	return 0
}

func plural(count int, word string) string {
	if count == 1 {
		return word
	}

	return word + "s"
}

// clickInbox acts on a click above the conversation: a card opens in its
// dialog, a row selects its worker, and the table's title switches the
// filter.
func (m model) clickInbox(y int) (tea.Model, tea.Cmd) {
	g := m.geometry()
	view := m.inboxTop(g.body.w, g.body.h)
	line := y - g.body.y
	if card, ok := view.cards[line]; ok {
		cmd := m.openCard(card)
		return m, cmd
	}
	if item, ok := view.rows[line]; ok {
		// A header folds or unfolds its section, a row selects its worker or subagent.
		m.selectListItem(item)
		return m, nil
	}
	if line == view.filterLine {
		cmd := m.toggleInboxFilter()
		return m, cmd
	}

	return m, nil
}

// inboxFooterButtons is the Inbox's footer. It holds no decision.
func (m model) inboxFooterButtons() []button {
	buttons := m.draftDeliveryButtons()
	if cards := m.needsYouCards(); len(cards) > 0 {
		b := m.cardButton(cards[0])
		b.action = "inbox-review"
		buttons = append(buttons, b)
	}
	if worker, _, failed := m.selectedFailedWorker(); failed {
		buttons = append(buttons, button{key: m.keys.ctrl("R"), label: "retry", action: "retry", compact: m.isNarrow()})
		if offersModelRestart(worker) {
			buttons = append(buttons, button{key: "F8", label: "restart", action: "model-picker", compact: m.isNarrow()})
		}
	}
	if card, result := m.selectedInboxAttention(); card != nil || result != "" {
		buttons = append(buttons, button{key: m.keys.alt("R"), label: "inspect selected", action: "inbox-selected", compact: m.isNarrow()})
	}

	// Attention, close, the way back to the main screen and "?" are in the
	// fixed second row.
	buttons = append(buttons, m.filterButton())
	if m.showsChangesButton() {
		buttons = append(buttons, m.changesButton())
	}
	if len(buttons) > footerKeyLimit {
		buttons = buttons[:footerKeyLimit]
	}

	return buttons
}

// filterButton switches the table's filter; its label is what the key
// switches to.
func (m model) filterButton() button {
	label := "active & unread"
	if m.inboxNeedsReading {
		label = "all"
	}

	return button{key: m.keys.ctrl("F"), label: label, action: "inbox-filter", compact: m.isNarrow()}
}

// inboxButton is the header's switch between the two screens.
func (m model) inboxButton() button {
	s := m.theme()
	// Below 100 columns the switch is compact, and below 65 it is its name
	// alone, so the session tabs keep their room.
	b := button{key: m.keys.ctrl("L"), label: "inbox", action: "inbox", compact: m.width < 100}
	if m.isNarrow() {
		b = button{label: "inbox", action: "inbox", style: s.tab}
	}
	if m.inboxOpen {
		b.style = s.selectedTab
	}

	return b
}
