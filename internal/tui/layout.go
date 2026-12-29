package tui

import (
	"slices"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

type rect struct{ x, y, w, h int }

func (r rect) contains(x, y int) bool {
	return x >= r.x && x < r.x+r.w && y >= r.y && y < r.y+r.h
}

// geometry is the screen layout shared by rendering and mouse handling.
type geometry struct {
	narrow  bool
	compact bool
	body    rect
	workers rect
	history rect
	preview rect
}

func (m model) isNarrow() bool {
	return m.width < 65
}

func (m model) geometry() geometry {
	width := max(1, m.width)
	headerHeight := 1 + len(m.headerStatusLines())
	body := rect{x: 0, y: headerHeight, w: width, h: max(3, m.height-headerHeight-m.footerHeight())}
	g := geometry{narrow: m.isNarrow(), compact: m.compactShown(), body: body}
	if m.decisionInspection.view == decisionDiff {
		g.history = body
		return g
	}
	if m.inboxShown() {
		// The Inbox stacks the cards and the table above the conversation,
		// which takes the full width.
		top := min(m.inboxTopRows(width, body.h), max(0, body.h-3))
		g.workers = rect{x: 0, y: body.y, w: width, h: top}
		g.history = rect{x: 0, y: body.y + top, w: width, h: body.h - top}
		return g
	}
	if g.compact {
		if !m.discovered || m.discoverErr != nil || m.err != nil && !m.combinedConversations() || m.current == "" || m.setupShown() {
			return g
		}
		g.workers = body
		if m.hasSelectedWorker() && m.err == nil {
			const previewRows = 3
			listHeight := body.h - previewRows
			// Keep the roomy layout's preview when its list scrolls. In smaller
			// terminals a preview only uses rows the list can spare.
			if width >= 100 && body.h >= 20 || listHeight >= m.compactListHeight() {
				g.workers.h = listHeight
				g.preview = rect{x: body.x, y: body.y + g.workers.h, w: width, h: previewRows}
			}
		}
		return g
	}
	if g.narrow {
		contentRows := m.compactWorkerRows()
		limit := max(4, body.h/3)
		if m.combinedConversations() {
			contentRows = limit
		}
		if m.showsSectionHeaders() {
			limit = max(limit, min(2+1+workerEntryRows, body.h-3))
		}

		if agents := len(m.claudeSubagents()); agents > 0 {
			contentRows += m.subagentHeadings() + agents*nativeEntryRows
			limit = max(limit, min(2+1+nativeEntryRows, body.h-3))
		}

		rows := min(max(workerEntryRows, contentRows)+2, limit)
		// The conversation keeps five rows: border, one line, separator, the
		// message input and border. The list gives way, down to three rows.
		rows = min(rows, max(3, body.h-5))
		g.workers = rect{x: 0, y: body.y, w: width, h: rows}
		g.history = rect{x: 0, y: body.y + rows, w: width, h: max(3, body.h-rows)}
		return g
	}
	side := min(38, max(minWorkerSidebarWidth, width/3))
	if m.showsSectionHeaders() {
		side = min(72, max(32, width/3))
	}
	if width >= 80 && !m.flatWorkerList() && m.hasWorkerOverview() {
		// Reserve room for a task, the version and the effort even when
		// one private service needs no conversation headers.
		side = min(72, max(34, width*2/5))
	}

	g.workers = rect{x: 0, y: body.y, w: side, h: body.h}
	g.history = rect{x: side, y: body.y, w: width - side, h: body.h}
	return g
}

func (m model) headerStatusLines() []string {
	s := m.theme()
	width := max(1, m.width)

	var notices []string
	if m.err != nil && m.compactShown() && m.combinedConversations() {
		notice := " Connection lost · " + oneLine(m.currentTabLabel("", "")) + " · retrying"
		notices = append(notices, s.renderBar(nil, width, s.warning.Render(ansi.Truncate(notice, width-1, "…"))))
	}
	if text := historyProblemsNotice(m.data.HistoryProblems); text != "" {
		notice := s.bar.Inherit(s.failure).Render(" " + ansi.Truncate(text, max(1, width-2), "…"))
		notices = append(notices, s.renderBar(nil, width, notice))
	}

	if m.approvalError != "" {
		notice := s.bar.Inherit(s.failure).Render(" " + ansi.Truncate(m.approvalError, max(1, width-2), "…"))
		notices = append(notices, s.renderBar(nil, width, notice))
	}
	if m.decisionExpired != "" {
		text := "Esc dismiss · " + m.decisionExpired
		notice := s.bar.Inherit(s.warning).Render(" " + ansi.Truncate(text, max(1, width-2), "…"))
		notices = append(notices, s.renderBar(nil, width, notice))
	}
	if m.question != nil && m.question.err != nil {
		text := " " + clean(m.question.err.Error())
		notice := s.bar.Inherit(s.failure).Render(ansi.Truncate(text, max(1, width-1), "…"))
		notices = append(notices, s.renderBar(nil, width, notice))
	}

	if text := m.attentionNotice; text != "" {
		if text == noAttentionNotice && (m.attentionCoverageMissing() || m.hasWorkerOverview() && m.workerOverview().partial) {
			text = "Attention overview incomplete"
		}
		notice := s.bar.Inherit(s.muted).Render(" " + ansi.Truncate(text, max(1, width-2), "…"))
		notices = append(notices, s.renderBar(nil, width, notice))
	}

	if m.modelNotice != "" {
		notice := s.bar.Inherit(s.success).Render(" " + m.modelNotice)
		notices = append(notices, s.renderBar(nil, width, notice))
	}

	available := max(0, m.height-m.footerHeight()-4)
	notices = notices[:min(len(notices), available)]
	limits := m.planLimitLines()
	lines := append(limits[:min(len(limits), available-len(notices))], notices...)
	if len(lines) < available && m.height >= 20 && m.hasMainKeys() && !m.inboxShown() && m.hasWorkerOverview() {
		if overview := m.workerOverviewLine(); overview != "" {
			lines = append(lines, s.renderBar(nil, width, s.bar.Render(overview)))
		}
	}
	return lines
}

const (
	minWorkerSidebarWidth = 27
	workerCardRows        = 6
	workerEntryRows       = 2
	nativeEntryRows       = 2
)

func (g geometry) workerRows() int {
	if g.compact || g.narrow || g.workers.h-2 < workerCardRows {
		return workerEntryRows
	}

	return workerCardRows
}

func (m model) composerRows() int {
	if !m.hasSelectedWorker() {
		return 0
	}
	draft := m.drafts[m.data.Workers[m.selected].ID]
	rows := 1
	if m.fullComposer() {
		rows += 2 // recipient and delivery choices
		if slices.Contains(draft.text, '\n') {
			rows++
		}
	}
	if draft.notice != "" {
		rows++
	}
	if draft.err != nil {
		rows++
	}
	return rows
}

// historyArea is the part of the history box that shows conversation lines.
func (m model) historyArea() rect {
	area, _ := m.historyLayout()
	return area
}

func (m model) historyLayout() (rect, []string) {
	h := m.geometry().history
	rows := h.h - 2
	if composer := m.composerRows(); composer > 0 {
		rows -= composer + 1
	}

	width := max(1, h.w-4)
	// The cause of a failed request stays pinned above the scrolling history.
	var failure []string
	var status []string
	if rows >= 8 && m.compactConversation() && m.hasSelectedWorker() && !m.detailOpen() {
		status = append(status, m.conversationMetadata(m.data.Workers[m.selected], width))
		rows--
	}
	if worker, _, failed := m.selectedFailedWorker(); failed {
		failure = m.failureLines(worker, width, rows-1)
	}
	status = append(status, failure...)
	return rect{x: h.x + 2, y: h.y + 1 + len(status), w: width, h: max(1, rows-len(failure))}, status
}

func (m model) historyHeight() int {
	return m.historyArea().h
}

// button is a clickable shortcut in the footer or the header.
type button struct {
	compact bool
	key     string
	label   string
	action  string
	style   lipgloss.Style
}

type placed struct {
	button
	x, w int
}

func (s *theme) renderButton(b button) string {
	if b.key == "" {
		return b.style.Render(" " + b.label + " ")
	}
	key := s.key
	if b.style.GetBackground() != (lipgloss.NoColor{}) {
		key = b.style
	}
	if b.compact {
		return key.Render(b.key) + s.keyLabel.Render(" "+b.label)
	}
	return key.Render(" "+b.key) + s.keyLabel.Render(" "+b.label+" ")
}

// place lays out buttons left to right with one space between them. The last
// button is kept at the right edge when there is room for it.
func (s *theme) place(buttons []button, width int, pinLast bool) []placed {
	var result []placed
	reserved := 0
	if pinLast && len(buttons) > 0 {
		reserved = lipgloss.Width(s.renderButton(buttons[len(buttons)-1])) + 1
	}
	x := 0
	for index, b := range buttons {
		w := lipgloss.Width(s.renderButton(b))
		if pinLast && index == len(buttons)-1 {
			if width-w >= x {
				result = append(result, placed{button: b, x: width - w, w: w})
			}
			break
		}
		if x+w > width-reserved {
			continue
		}
		result = append(result, placed{button: b, x: x, w: w})
		x += w + 1
	}
	return result
}

func (s *theme) renderBar(buttons []placed, width int, prefix string) string {
	var line strings.Builder
	line.WriteString(prefix)
	x := lipgloss.Width(prefix)
	for _, b := range buttons {
		if b.x > x {
			line.WriteString(s.bar.Render(strings.Repeat(" ", b.x-x)))
		}
		line.WriteString(s.renderButton(b.button))
		x = b.x + b.w
	}
	if x < width {
		line.WriteString(s.bar.Render(strings.Repeat(" ", width-x)))
	}
	return ansi.Truncate(line.String(), width, "")
}

func hit(buttons []placed, x int) string {
	for _, b := range buttons {
		if x >= b.x && x < b.x+b.w {
			return b.action
		}
	}
	return ""
}

// archiveButton opens the archive. In a narrow terminal it is its name alone,
// like the Inbox button, so the session tabs keep their room; the key help and
// the empty list name the key.
func (m model) archiveButton() button {
	if m.isNarrow() {
		return button{label: "archive", action: "archive", style: m.theme().tab}
	}

	return button{key: m.keys.ctrl("Y"), label: "archive", action: "archive", compact: m.width < 100}
}

// The header shows the brand and one tab per running session.
const brand = " ◆ Better Orchestrator "

// sessionWorkerCounts counts the session's workers that need the user and
// the ones that are working. A session whose workers are not loaded yet falls
// back on the counts of the discovery.
func (m model) sessionWorkerCounts(tab sessionTab) (needs, busy int) {
	data := tab.data
	if tab.info.ID == m.current {
		data = m.data
	}
	if data.Requests == nil && tab.info.ID != m.current {
		return tab.approvals, tab.working
	}

	counts := m.stateCounts(tab.info.ID, data)
	return counts[stateNeedsYou], counts[stateWorking]
}

// workerCountMarker is " ◉2": the state's glyph and the number of workers.
func workerCountMarker(state workerState, workers int) string {
	if workers == 0 {
		return ""
	}

	return " " + state.glyph() + strconv.Itoa(workers)
}

func (m model) header() string {
	s := m.theme()

	layout := m.headerLayout()
	prefix := s.brand.Render(layout.brand) + s.bar.Render(" ")
	return s.renderBar(layout.tabs, m.width, prefix)
}

func (m model) footerButtons() []button {
	buttons := m.screenFooterButtons()
	if !m.mouseFree || slices.ContainsFunc(buttons, func(b button) bool { return b.action == "mouse" }) {
		return buttons
	}

	if m.hasMainKeys() {
		return append(buttons[:len(buttons):len(buttons)], m.mouseFreeButton())
	}

	// The reminder goes before the pinned last button (quit), so that it
	// never pushes out a dialog's confirm key or the cancel button.
	last := len(buttons) - 1
	return append(buttons[:last:last], m.mouseFreeButton(), buttons[last])
}

func (m model) screenFooterButtons() []button {
	s := m.theme()

	quit := button{key: m.keys.ctrl("C"), label: "quit", action: "quit"}
	if m.closeConfirmation != nil && m.closeConfirmation.interrupt != nil {
		// As for a section close, a second click must never confirm.
		back := button{key: "Esc", label: "back", action: "esc"}
		if !m.interruptStillApplies(m.closeConfirmation.interrupt) {
			return []button{back}
		}
		return []button{{key: "Enter", label: "interrupt & send", style: s.deny}, back}
	}
	if m.closeConfirmation != nil && m.closeConfirmation.cancel {
		return []button{
			{key: "Enter", label: "cancel worker", action: "confirm-cancel", style: s.deny},
			{key: "Esc", label: "keep working", action: "esc"},
		}
	}
	if m.closeConfirmation != nil {
		confirm := button{key: "Enter", label: "close worker", action: "confirm-close", style: s.deny}
		if section := m.sectionClose(); section != nil {
			// Only the Enter key closes a section. The label has no action, so
			// that a second click on the spot of "F1 close section", which
			// opened the dialog, does not confirm it unread.
			confirm = button{key: "Enter", label: "close section", style: s.deny}
			if section.selection != closeAllWorkers {
				confirm.label = "close " + section.selection.adjective()
			}
			if section.pending() {
				confirm = button{label: "Checking worktrees…", style: s.muted}
			}
		}

		return []button{
			confirm,
			{key: "Esc", label: "back", action: "esc"},
			quit,
		}
	}
	if m.archive != nil && m.cleanup == nil {
		buttons := []button{{key: "Esc", label: "back", action: "esc"}}
		if !m.archive.reading && len(m.archive.workers) > 0 {
			buttons = append(buttons, button{key: "Enter", label: "open", action: "archive-open"})
		}
		if m.canCleanArchivedWorktree() {
			buttons = append(buttons, m.cleanupButton())
		}
		if m.archive.reading {
			buttons = append(buttons, button{key: m.keys.ctrlPair("U", "D"), label: "scroll", action: "pgdown"}, m.rawButton(m.archive.workers[m.archive.selected].Worker.ID))
		}
		return append(buttons, quit)
	}
	if m.help != nil {
		return []button{
			{key: "Esc", label: "back", action: "esc"},
			{key: m.keys.ctrlPair("U", "D"), label: "scroll", action: "pgdown", compact: m.isNarrow()},
			quit,
		}
	}
	if m.decisionInspecting() {
		return append(m.decisionNavigationButtons(), quit)
	}
	if m.quotas != nil {
		return []button{
			{key: "Esc", label: "back", action: "esc"},
			{key: "r", label: "refresh", action: "quotas-refresh", compact: m.isNarrow()},
			{key: m.keys.ctrlPair("U", "D"), label: "scroll", action: "pgdown", compact: m.isNarrow()},
			quit,
		}
	}
	attention := m.attentionButton()
	cancel := m.cancelButton()
	if m.settingsDialog != nil {
		if m.settingsDialog.pending {
			return []button{{label: "Saving settings…", style: s.muted}, quit}
		}

		return []button{
			{key: "Enter", label: "save", action: "save-settings"},
			{key: "Esc", label: "back", action: "esc"},
			quit,
		}
	}
	if m.modelPicker != nil {
		picker := m.modelPicker
		buttons := []button{{key: "Esc", label: "back", action: "esc"}}
		switch {
		case picker.loading || picker.saving || len(picker.options) == 0:
		case picker.confirm:
			buttons = append([]button{{key: "Enter", label: "cancel and restart", action: "apply-model", style: s.allow}}, buttons...)
		case picker.running != "":
			buttons = append([]button{
				{key: "Enter", label: "next request", action: "apply-model", style: s.allow},
				{key: m.keys.ctrl("R"), label: "restart now", action: "restart-running"},
			}, buttons...)
		default:
			label := "apply"
			if picker.restart {
				label = "restart"
			}
			buttons = append([]button{{key: "Enter", label: label, action: "apply-model", style: s.allow}}, buttons...)
		}
		return append(buttons, quit)
	}
	if m.restart != nil {
		if m.restart.pending {
			return []button{{label: "Restarting request…", style: s.muted}, quit}
		}

		label := "restart"
		if m.restart.confirm {
			label = "cancel and restart"
		}
		return []button{
			{key: "Enter", label: label, action: "restart-worker", style: s.allow},
			{key: "Esc", label: "back", action: "esc"},
			quit,
		}
	}
	if m.dismiss != nil {
		if m.dismiss.pending {
			return []button{{label: "Dismissing finding…", style: s.muted}, quit}
		}

		return []button{
			{key: "Enter", label: "dismiss", action: "dismiss-finding-confirm", style: s.deny},
			{key: "Esc", label: "back", action: "esc"},
			quit,
		}
	}
	if m.rename != nil {
		if m.rename.ownerID != "" {
			if m.rename.pending {
				return []button{{label: "Saving label…", style: s.muted}, quit}
			}

			return []button{
				{key: "Enter", label: "save", action: "save-name"},
				{key: "Esc", label: "back", action: "esc"},
				quit,
			}
		}
		if m.rename.pending {
			return []button{{label: "Saving name…", style: s.muted}, quit}
		}

		return []button{
			{key: "Enter", label: "save", action: "save-name"},
			{key: "Tab", label: "field", action: "rename-field"},
			{key: "Esc", label: "back", action: "esc"},
			quit,
		}
	}
	if m.cleanup != nil {
		buttons := []button{}
		if m.canRemove(len(m.cleanupLines())) {
			buttons = append(buttons, button{key: "r", label: "Remove worktree", action: "remove", style: s.deny, compact: m.isNarrow()})
		}
		if m.cleanup.pending && m.cleanup.preview.Token != "" {
			buttons = append(buttons, button{label: "Removing worktree…", style: s.keyLabel})
		}
		return append(buttons,
			button{key: m.keys.ctrlPair("U", "D"), label: "scroll", action: "pgdown", compact: m.isNarrow()},
			button{key: "Esc", label: "back", action: "esc", compact: m.isNarrow()}, quit)
	}
	if m.question != nil {
		if m.question.question.State != "pending" {
			return []button{{key: "Esc", label: "back", action: "esc"}, quit}
		}
		if m.question.submitting {
			return []button{{label: "Sending answer…", style: s.muted}, quit}
		}
		label := "send answer"
		if m.question.prompt+1 < len(m.question.question.Prompts) {
			label = "next question"
		}
		buttons := []button{{key: "Enter", label: label, action: "answer-question", compact: m.isNarrow()}}
		if m.question.question.Declinable {
			buttons = append(buttons, button{key: m.keys.ctrl("X"), label: "decline", action: "decline-question", compact: m.isNarrow()})
		}
		if !m.hasDecisionNavigationRow() {
			buttons = append(buttons, m.decisionNavigationButtons()...)
		}
		return append(buttons, cancel, attention, quit)
	}
	if m.review != nil {
		if m.review.submitting {
			return []button{{label: "Submitting decision…", style: s.keyLabel}, quit}
		}
		var buttons []button
		if m.canAllow(len(m.reviewLines())) {
			buttons = append(buttons, button{key: "a", label: "Allow once", action: "allow", style: s.allow})
			if m.review.approval.Grant != "" {
				buttons = append(buttons, button{key: "w", label: "Allow for this worker", action: core.DecisionAllowForWorker, style: s.allow})
			}
			if m.review.approval.TrustedCommands != nil {
				buttons = append(buttons, button{key: "r", label: "Trust repository commands", action: core.DecisionTrustRepository, style: s.allow})
			}
		} else {
			buttons = append(buttons, button{key: m.keys.ctrl("D"), label: "for remaining details", action: "pgdown"})
		}
		// Cancel comes before attention and scroll, so a narrow footer that
		// drops buttons from the end keeps it while the approval is reviewed.
		buttons = append(buttons,
			button{key: "d", label: "Deny", action: "deny", style: s.deny},
			cancel, attention)
		if !m.hasDecisionNavigationRow() {
			buttons = append(buttons, m.decisionNavigationButtons()...)
		}
		return append(buttons, quit)
	}

	if m.changes != nil {
		return m.worktreeChangesButtons(quit)
	}
	if m.inboxShown() {
		return m.inboxFooterButtons()
	}

	return m.mainFooterButtons()
}

// rawButton switches the conversation between rendered Markdown and raw text.
func (m model) rawButton(workerID string) button {
	label := "raw"
	if m.rawConversations[workerID] {
		label = "rendered"
	}

	return button{key: m.keys.ctrl("T"), label: label, action: "toggle-raw", compact: m.isNarrow()}
}

// Keep list controls on the worker pane so they stay visible alongside the
// worker actions even when the terminal is only 50 columns wide.
func (m model) workerListControls(width int) []placed {
	var buttons []button
	if section, ok := m.selectedSection(); ok {
		label := "fold"
		if m.foldedSections[section] {
			label = "unfold"
		}

		buttons = append(buttons, button{key: m.keys.ctrl("G"), label: label, action: "fold-section", compact: true})
	}

	buttons = append(buttons, button{key: "F2", label: "group", action: "worker-layout", compact: true})
	return m.theme().place(buttons, width, false)
}

func (m model) cleanupButton() button {
	return button{key: "F6", label: "cleanup", action: "cleanup", compact: m.isNarrow()}
}

func (m model) cancelButton() button {
	label := "cancel worker"
	if m.isNarrow() {
		label = "stop"
	}

	return button{key: m.keys.ctrl("K"), label: label, action: "cancel", compact: m.isNarrow()}
}

// hasMainKeys is true on the screens whose footer has the fixed second row of
// main keys: the main screen and the Inbox. Dialogs and the worktree changes
// keep their one row.
func (m model) hasMainKeys() bool {
	return m.closeConfirmation == nil && m.archive == nil && m.quotas == nil && m.help == nil &&
		m.settingsDialog == nil && m.modelPicker == nil && m.restart == nil && m.dismiss == nil &&
		m.rename == nil && m.cleanup == nil && m.question == nil &&
		m.review == nil && m.changes == nil
}

// The main screen and Inbox have a fixed second row. Narrow decision dialogs
// put inspection keys on a second row so the action and return keys fit.
func (m model) footerHeight() int {
	if m.hasMainKeys() || m.hasDecisionNavigationRow() {
		return 2
	}

	return 1
}

func (m model) footerRows() [][]placed {
	rows := [][]placed{m.footerPlaced()}
	if m.hasMainKeys() {
		rows = append(rows, m.mainKeysPlaced())
	} else if m.hasDecisionNavigationRow() {
		rows = append([][]placed{m.theme().place(m.decisionNavigationButtons(), m.width, false)}, rows...)
	}

	return rows
}

// footerPlaced is the main action row, below any decision navigation.
func (m model) footerPlaced() []placed {
	return m.theme().place(m.footerButtons(), m.width, !m.hasMainKeys())
}

func (m model) footer() []string {
	s := m.theme()
	var lines []string
	for _, row := range m.footerRows() {
		lines = append(lines, s.renderBar(row, m.width, ""))
	}

	return lines
}

// mouse handles clicks and the scroll wheel.
func (m model) mouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	wheel := 0
	switch msg.Button {
	case tea.MouseButtonWheelUp:
		wheel = -1
	case tea.MouseButtonWheelDown:
		wheel = 1
	case tea.MouseButtonLeft:
		if msg.Action != tea.MouseActionPress {
			return m, nil
		}
	default:
		return m, nil
	}

	if wheel != 0 {
		switch {
		case m.help != nil:
			m.scrollHelp(wheel * 3)
		case m.decisionInspecting():
			m.scrollDecisionInspection(wheel * 3)
		case m.closeConfirmation != nil:
			m.scrollSectionClose(wheel * 3)
		case m.archive != nil && m.cleanup == nil:
			m.scrollArchive(wheel)
		case m.quotas != nil:
			m.scrollQuotas(wheel * 3)
		case m.modelPicker != nil:
			if wheel < 0 {
				return m.modelPickerAction("up")
			}
			return m.modelPickerAction("down")
		case m.rename != nil || m.restart != nil || m.dismiss != nil || m.settingsDialog != nil:
			return m, nil
		case m.cleanup != nil:
			m.cleanup.offset = min(max(0, len(m.cleanupLines())-m.reviewHeight()), max(0, m.cleanup.offset+wheel*3))
		case m.question != nil:
			m.scrollQuestion(wheel * 3)
		case m.review != nil:
			m.review.offset = min(max(0, len(m.reviewLines())-m.reviewHeight()), max(0, m.review.offset+wheel*3))
		case m.setupShown() && m.geometry().body.contains(msg.X, msg.Y):
			m.scrollSetup(wheel * 3)
		case m.inboxShown() && !m.geometry().history.contains(msg.X, msg.Y):
			m.moveInboxSelection(wheel)
		case m.geometry().workers.contains(msg.X, msg.Y):
			m.moveListSelection(wheel)
		case m.compactShown():
			// The task preview and the space outside the list do not scroll chat.
		case m.changes != nil:
			m.scrollWorktreeChanges(wheel * 3)
		case m.detailOpen():
			m.scrollDetail(wheel * 3)
		default:
			m.scrollLines(wheel * 3)
		}
		return m, nil
	}

	footerHeight := m.footerHeight()
	footerRow := msg.Y - (max(1, m.height) - footerHeight)
	if footerRow >= 0 && footerRow < footerHeight {
		if action := hit(m.footerRows()[footerRow], msg.X); action != "" {
			return m.trigger(action)
		}
		return m, nil
	}
	if m.sectionClose() != nil {
		if !m.geometry().body.contains(msg.X, msg.Y) {
			return m.closeConfirmationAction("esc")
		}
		return m, nil
	}
	if msg.Y == 0 {
		if action := hit(m.headerTabs(), msg.X); action != "" {
			return m.trigger(action)
		}
		return m, nil
	}
	if m.help != nil {
		return m.clickHelp(msg.Y)
	}
	if m.decisionInspecting() {
		return m, nil
	}
	if m.closeConfirmation != nil {
		return m, nil
	}
	if m.archive != nil && m.cleanup == nil {
		return m.clickArchive(msg.Y)
	}
	if m.quotas != nil {
		return m, nil
	}
	if m.modelPicker != nil {
		return m.clickModelPicker(msg.X, msg.Y)
	}
	if m.settingsDialog != nil {
		return m.clickSettings(msg.X, msg.Y)
	}

	if m.question != nil {
		return m.clickQuestion(msg.Y)
	}

	if m.cleanup != nil || m.review != nil || m.rename != nil || m.restart != nil || m.dismiss != nil || m.setupShown() {
		return m, nil
	}
	g := m.geometry()
	if m.inboxShown() && !g.history.contains(msg.X, msg.Y) {
		return m.clickInbox(msg.Y)
	}
	if !m.inboxShown() && g.workers.contains(msg.X, msg.Y) {
		row := msg.Y - g.workers.y - 1
		column := msg.X - g.workers.x
		if row == g.workers.h-2 && len(m.data.Workers) > 0 {
			if action := hit(m.workerListControls(g.workers.w-4), column-2); action != "" {
				return m.trigger(action)
			}
		}

		if column >= 2 && column < g.workers.w-2 && row >= 0 && row < g.workers.h-2 {
			for _, entry := range m.workerListEntries(g) {
				if row >= entry.row && row < entry.row+entry.rows {
					m.selectListItem(entry.workerListItem)
					break
				}
			}
		}
		return m, nil
	}

	if g.compact || m.changes != nil {
		return m, nil
	}

	// A click on the header opens the detail view behind it, and closes it.
	if msg.Y == g.history.y && g.history.contains(msg.X, msg.Y) && m.hasSelectedWorker() && !m.inboxShown() {
		m.toggleDetail()
		return m, nil
	}

	area := m.historyArea()
	if area.contains(msg.X, msg.Y) && m.hasSelectedWorker() && !m.detailOpen() {
		lines := m.historyLines(area.w)
		start := m.historyStart(lines)
		index := start + msg.Y - area.y
		if index < len(lines.targets) {
			target := lines.targets[index]
			switch {
			case target.approval:
				return m.trigger("review")
			case target.pendingQuestion != "":
				m.openQuestion(target.requestID, target.pendingQuestion)
			case target.sectionButton:
				m.toggleHistorySection(target.section, target.preview)
				after := m.historyLines(area.w)
				m.keepHistoryLine(after, after.sectionIndex(target.section), msg.Y-area.y)
			case target.resultID != "":
				cmd := m.openResult(target.resultID)
				return m, cmd
			case target.group != (toolGroupKey{}):
				if target.preview {
					key := summaryKey(target.group.workerID, target.section.request)
					m.expandedGroups[key] = true
				}
				m.focusedGroups[target.group.workerID] = target.group
				m.toggleGroup()
				// Keep the clicked group on the same screen row.
				after := m.historyLines(area.w)
				m.keepHistoryLine(after, after.focused, msg.Y-area.y)
				m.followGroup = false
			}
		}
	}
	return m, nil
}
