package tui

import (
	"slices"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

type decisionOrigin struct {
	selection     workerListSelection
	offset        int
	focusedResult string
	followGroup   bool
}

type decisionView int

const (
	decisionForm decisionView = iota
	decisionCheck
	decisionDiff
)

type decisionInspection struct {
	view, back  decisionView
	checkOffset int
}

func (m *model) rememberDecisionOrigin() {
	m.decisionOrigin = &decisionOrigin{selection: m.currentListSelection(), offset: m.offset,
		focusedResult: m.focusedResult, followGroup: m.followGroup}
}

func (m *model) returnFromDecision() {
	m.clearDecisionInspection()
	origin := m.decisionOrigin
	m.decisionOrigin = nil
	if origin == nil {
		return
	}
	switch origin.selection.kind {
	case workerRow:
		index := slices.IndexFunc(m.data.Workers, func(worker core.Worker) bool { return worker.ID == origin.selection.id })
		if index < 0 {
			return
		}
		m.selectWorker(index)
	case sectionRow:
		m.focusSection(origin.selection.section)
	case subagentRow:
		m.selectNativeRow(origin.selection)
	}
	m.offset, m.focusedResult, m.followGroup = origin.offset, origin.focusedResult, origin.followGroup
}

func (m *model) expireDecision(notice string) {
	m.decisionExpired = notice
	m.returnFromDecision()
}

func (m model) decisionRequestMatches(worker core.Worker, requestID string) bool {
	request, exists := m.data.Requests[requestID]
	return exists && !worker.Closed && slices.Contains(worker.RequestIDs, requestID) &&
		(request.WorkerID == "" || request.WorkerID == worker.ID) &&
		(request.RequestID == "" || request.RequestID == requestID)
}

func (m model) decisionRequestAvailable(workerID, requestID string) bool {
	request := m.data.Requests[requestID]
	if core.RequestFinished(request.Status) || request.Status == "canceling" {
		return false
	}
	return slices.ContainsFunc(m.data.Workers, func(worker core.Worker) bool {
		return worker.ID == workerID && m.decisionRequestMatches(worker, requestID)
	})
}

func (m model) decisionTarget() (workerID, requestID string) {
	if m.question != nil {
		return m.question.workerID, m.question.requestID
	}
	if m.review != nil {
		return m.review.workerID, m.review.requestID
	}
	return "", ""
}

func (m model) decisionTitle(label string, width int) string {
	room := boxTitleRoom(width) - len(label) - 3
	if m.question != nil {
		return label + " · " + fitWorkerName(m.question.workerName, room)
	}
	workerID, _ := m.decisionTarget()
	for _, worker := range m.data.Workers {
		if worker.ID == workerID {
			return label + " · " + fitWorkerName(worker.DisplayName(), room)
		}
	}
	return label
}

func (m model) decisionInspecting() bool {
	return m.decisionInspection.view != decisionForm
}

func (m *model) clearDecisionInspection() {
	if m.decisionInspecting() {
		m.changes = nil
	}
	m.decisionInspection = decisionInspection{}
}

func (m *model) backFromDecisionInspection() {
	inspection := &m.decisionInspection
	inspection.view, inspection.back = inspection.back, decisionForm
	if inspection.view != decisionDiff {
		m.changes = nil
	}
}

func (m *model) openDecisionDiff() tea.Cmd {
	workerID, _ := m.decisionTarget()
	if !m.hasSelectedWorker() || m.data.Workers[m.selected].ID != workerID || !m.showsChangesButton() {
		return nil
	}
	inspection := &m.decisionInspection
	if inspection.view == decisionDiff {
		return nil
	}
	inspection.view, inspection.back = decisionDiff, inspection.view
	if m.changes != nil && m.changes.workerID == workerID {
		return nil
	}
	m.changes = &worktreeReview{workerID: workerID}
	return m.loadWorktreeChanges()
}

func (m model) decisionInspectionAction(action string) (tea.Model, tea.Cmd) {
	switch action {
	case "quit":
		return m, tea.Quit
	case "esc":
		m.backFromDecisionInspection()
	case "decision-check":
		inspection := &m.decisionInspection
		if inspection.view == decisionCheck {
			m.backFromDecisionInspection()
		} else {
			inspection.view, inspection.back = decisionCheck, inspection.view
		}
	case "decision-diff":
		cmd := m.openDecisionDiff()
		return m, cmd
	case "up":
		m.scrollDecisionInspection(-1)
	case "down":
		m.scrollDecisionInspection(1)
	case "pgup":
		m.scrollDecisionInspection(-m.reviewHeight())
	case "pgdown":
		m.scrollDecisionInspection(m.reviewHeight())
	}
	return m, nil
}

func (m model) decisionCheckLines() []string {
	_, requestID := m.decisionTarget()
	request := m.data.Requests[requestID]
	lines := checkLines(request.Check)
	if len(lines) == 0 {
		lines = []string{"Check · unavailable"}
	}
	lines = append(lines, testRunLines(request.LatestTest())...)
	s := m.theme()
	var wrapped []string
	for _, line := range lines {
		wrapped = append(wrapped, wrapStyled(clean(line), m.reviewWidth(), s.text)...)
	}
	return wrapped
}

func (m *model) scrollDecisionInspection(delta int) {
	if m.decisionInspection.view == decisionCheck {
		offset := &m.decisionInspection.checkOffset
		*offset = min(max(0, *offset+delta), max(0, len(m.decisionCheckLines())-m.reviewHeight()))
	} else if m.changes != nil {
		m.scrollWorktreeChanges(delta)
	}
}

func (m model) decisionNavigation() []button {
	buttons := []button{{key: "F6", label: "check", action: "decision-check", compact: true}}
	if m.showsChangesButton() {
		buttons = append(buttons, button{key: "F10", label: "diff", action: "decision-diff", compact: true})
	}
	return buttons
}

func (m model) decisionNavigationButtons() []button {
	buttons := []button{{key: "Esc", label: "back", action: "esc", compact: true}}
	buttons = append(buttons, m.decisionNavigation()...)
	scroll := m.keys.ctrlPair("U", "D")
	if m.isNarrow() {
		scroll = "PgDn"
	}
	return append(buttons, button{key: scroll, label: "scroll", action: "pgdown", compact: true},
		button{key: "?", label: "help", action: "help", compact: true})
}

func (m model) hasDecisionNavigationRow() bool {
	if !m.isNarrow() || m.help != nil || m.decisionInspecting() || m.closeConfirmation != nil ||
		m.archive != nil || m.quotas != nil || m.cleanup != nil {
		return false
	}
	if m.question != nil {
		// A second footer row needs room for the header and three frame rows.
		return m.height > 5 && m.question.question.State == "pending" && !m.question.submitting
	}
	return m.review != nil && !m.review.submitting
}
