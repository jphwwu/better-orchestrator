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

type decisionCheck struct{ offset int }

func (m *model) rememberDecisionOrigin() {
	m.decisionOrigin = &decisionOrigin{selection: m.currentListSelection(), offset: m.offset,
		focusedResult: m.focusedResult, followGroup: m.followGroup}
}

func (m *model) returnFromDecision() {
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
		m.selectClaudeSubagent(origin.selection.id)
	}
	m.offset, m.focusedResult, m.followGroup = origin.offset, origin.focusedResult, origin.followGroup
}

func (m *model) expireDecision(notice string) {
	if m.decisionInspecting() {
		m.changes, m.decisionCheck, m.decisionDiff = nil, nil, false
	}
	m.decisionExpired = notice
	m.returnFromDecision()
}

func (m model) decisionRequestAvailable(workerID, requestID string) bool {
	request, exists := m.data.Requests[requestID]
	if !exists || core.RequestFinished(request.Status) || request.Status == "canceling" ||
		(request.WorkerID != "" && request.WorkerID != workerID) {
		return false
	}
	return slices.ContainsFunc(m.data.Workers, func(worker core.Worker) bool {
		return worker.ID == workerID && !worker.Closed && slices.Contains(worker.RequestIDs, requestID)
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
	workerID, _ := m.decisionTarget()
	for _, worker := range m.data.Workers {
		if worker.ID == workerID {
			return label + " · " + fitWorkerName(worker.DisplayName(), boxTitleRoom(width)-len(label)-3)
		}
	}
	return label
}

func (m model) decisionInspecting() bool {
	return m.decisionCheck != nil || m.decisionDiff
}

func (m *model) openDecisionDiff() tea.Cmd {
	workerID, _ := m.decisionTarget()
	if !m.hasSelectedWorker() || m.data.Workers[m.selected].ID != workerID || !m.showsChangesButton() {
		return nil
	}
	m.decisionCheck = nil
	if m.decisionDiff && m.changes != nil {
		return nil
	}
	m.decisionDiff = true
	m.changes = &worktreeReview{workerID: workerID}
	return m.loadWorktreeChanges()
}

func (m model) decisionInspectionAction(action string) (tea.Model, tea.Cmd) {
	switch action {
	case "quit":
		return m, tea.Quit
	case "esc":
		if m.decisionCheck != nil {
			m.decisionCheck = nil
		} else {
			m.changes, m.decisionDiff = nil, false
		}
	case "decision-check":
		if m.decisionCheck == nil {
			m.decisionCheck = &decisionCheck{}
		} else {
			m.decisionCheck = nil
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
	if m.decisionCheck != nil {
		check := m.decisionCheck
		check.offset = min(max(0, check.offset+delta), max(0, len(m.decisionCheckLines())-m.reviewHeight()))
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
	return append(buttons, button{key: "PgDn", label: "scroll", action: "pgdown", compact: true},
		button{key: "?", label: "help", action: "help", compact: true})
}

func (m model) hasDecisionNavigationRow() bool {
	if !m.isNarrow() || m.help != nil || m.decisionInspecting() || m.closeConfirmation != nil ||
		m.archive != nil || m.quotas != nil || m.cleanup != nil {
		return false
	}
	if m.question != nil {
		return m.question.question.State == "pending" && !m.question.submitting
	}
	return m.review != nil && !m.review.submitting
}
