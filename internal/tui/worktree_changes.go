package tui

import (
	"context"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

type worktreeReview struct {
	workerID     string
	data         core.WorktreeChanges
	inspection   *core.RequestChanges
	err          error
	offset       int
	load         *worktreeChangesLoad
	checkTarget  conversationCheckTarget
	holdObserved bool
	github       githubPRReview
}

type worktreeChangesLoad struct {
	workerID string
}

type worktreeChangesMessage struct {
	load       *worktreeChangesLoad
	data       core.WorktreeChanges
	inspection *core.RequestChanges
	err        error
}

func (m model) showsChangesButton() bool {
	if !m.hasSelectedWorker() {
		return false
	}
	worker := m.data.Workers[m.selected]
	return worker.Worktree != nil && !worker.Closed && !worker.WorktreeRemoved
}

func (m model) changesButton() button {
	return button{key: "F10", label: "changes", action: "changes", compact: m.isNarrow()}
}

func (m *model) openWorktreeChanges() tea.Cmd {
	if !m.hasSelectedWorker() {
		return nil
	}

	worker := m.data.Workers[m.selected]
	if worker.Closed || worker.WorktreeRemoved {
		return nil
	}
	m.detail = nil
	m.changes = &worktreeReview{workerID: worker.ID,
		github: githubPRReview{selection: m.githubPRSelections[worker.ID]}}
	return tea.Batch(m.loadWorktreeChanges(), m.loadGitHubPR(false))
}

func (m *model) loadWorktreeChanges() tea.Cmd {
	if m.demo != nil {
		m.changes.data = m.demo.worktrees[m.changes.workerID]
		if m.changes.data.Path == "" {
			m.changes.data.Unavailable = "No assigned worktree"
		}
		return nil
	}

	if m.client == nil {
		return nil
	}

	load := &worktreeChangesLoad{workerID: m.changes.workerID}
	m.changes.load, m.changes.err = load, nil
	m.changes.holdObserved = false
	worker := m.data.Workers[m.selected]
	delete(m.checkDifferences, worker.ID)
	m.changes.checkTarget = m.conversationCheckTarget(worker)
	requestID := worker.LatestRequestID
	finished := worker.Role == writingRole && core.RequestFinished(m.data.Requests[requestID].Status)
	client, parent := m.client, m.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(parent, 15*time.Second)
		defer cancel()

		if finished {
			inspection, err := client.InspectFinishedWorktree(ctx, load.workerID, requestID)
			return worktreeChangesMessage{load: load, data: inspection.Worktree, inspection: &inspection, err: err}
		}
		data, err := client.WorktreeChanges(ctx, load.workerID)
		return worktreeChangesMessage{load: load, data: data, err: err}
	}
}

func (m model) worktreeChangesKey(key string, msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.demo != nil && (strings.EqualFold(key, "r") || strings.EqualFold(key, "p")) {
		m.attentionNotice = demoActionNotice
		return m, nil
	}

	if m.changes.github.input != nil {
		return m.githubPRKey(msg)
	}

	switch key {
	case "r", "R":
		m.changes.offset = 0
		return m, tea.Batch(m.loadWorktreeChanges(), m.loadGitHubPR(true))
	case "p", "P":
		m.editGitHubPRSelection()
		return m, nil
	}

	actions := map[string]string{
		"ctrl+c": "quit", "esc": "close-changes", "f10": "close-changes",
		"pgup": "pgup", "pgdown": "pgdown", "up": "up", "down": "down",
		"tab": "next-session", "shift+tab": "previous-session", "enter": "test-source", "ctrl+g": "fold",
	}
	return m.trigger(actions[key])
}

func (m model) worktreeChangesButtons(quit button) []button {
	buttons := []button{
		{key: "Esc", label: "back", action: "close-changes", compact: m.isNarrow()},
		m.closeWorkerButton(),
		m.cancelButton(),
	}
	if m.latestTestRun() != nil {
		buttons = append(buttons, button{key: "Enter", label: "test source", action: "test-source", compact: m.isNarrow()})
	}

	return append(buttons, button{key: m.keys.ctrlPair("U", "D"), label: "scroll", action: "pgdown", compact: m.isNarrow()}, quit)
}

func (m *model) scrollPane(direction int) {
	if m.changes == nil && m.detailOpen() {
		m.scrollDetail(direction * m.historyHeight())
		return
	}
	if m.changes == nil {
		m.scrollHistory(direction)
		return
	}

	m.scrollWorktreeChanges(direction * m.worktreeChangesHeight())
}

func (m *model) scrollWorktreeChanges(delta int) {
	area := m.geometry().history
	lines := m.worktreeChangesLines(worktreeChangesWidth(area))
	maxStart := max(0, len(lines)-m.worktreeChangesHeight())
	m.changes.offset = min(maxStart, max(0, m.changes.offset+delta))
}

func (m model) worktreeChangesHeight() int {
	return max(1, m.geometry().history.h-2)
}

// Reserve a column for the scroll markers so a page boundary never clips evidence.
func worktreeChangesWidth(area rect) int {
	return max(1, area.w-5)
}

func (m model) visibleWorktreeChanges(area rect) []string {
	s := m.theme()
	width := worktreeChangesWidth(area)
	lines := m.worktreeChangesLines(width)
	height := m.worktreeChangesHeight()
	start := min(m.changes.offset, max(0, len(lines)-height))
	end := min(len(lines), start+height)
	visible := lines[start:end]

	if start > 0 {
		visible[0] = fit(visible[0], width) + s.muted.Render("↑")
	}
	if end < len(lines) && (start == 0 || len(visible) > 1) {
		visible[len(visible)-1] = fit(visible[len(visible)-1], width) + s.muted.Render("↓")
	}
	return visible
}

func (m model) worktreeChangesLines(width int) []string {
	pane, s := m.changes, m.theme()
	data := pane.data
	var lines []string
	if m.decisionInspection.view != decisionDiff {
		lines = append(lines, "R refresh changes, evidence and GitHub")
		if pane.github.input != nil {
			lines = append(lines, m.githubPRLines(width)...)
		}
	}
	worker := m.data.Workers[m.selected]
	newHold := worker.WorktreeHold != "" && (data.Recovery == nil || worker.WorktreeHold != data.Recovery.Hold)
	if newHold {
		lines = append(lines, "Worktree held · "+oneLine(worker.WorktreeHold))
	}
	inspection := pane.inspection
	if pane.load != nil || pane.err != nil {
		inspection = nil
	} else if inspection != nil {
		if inspection.RequestID == "" {
			lines = append(lines, "Acceptance unavailable · update the service")
			inspection = nil
		} else if newHold || pane.holdObserved && (data.Recovery == nil || data.Recovery.Hold == "") {
			lines = append(lines, "Acceptance unavailable · worktree hold observed · R refresh")
			inspection = nil
		} else if !m.currentInspection(worker, inspection) {
			lines = append(lines, "Acceptance unavailable · request or review changed · R refresh")
			inspection = nil
		} else {
			lines = append(lines, acceptanceStatusLines(inspection)...)
			if failure := firstFailedCheckLine(inspection.Check); failure != "" {
				lines = append(lines, failure)
			}
			lines = append(lines, "Next · "+oneLine(inspection.Acceptance.NextAction))
		}
	} else if m.client != nil && worker.Role == "writing" {
		lines = append(lines, "Acceptance unavailable · refresh after the request finishes")
	}

	// Keep any active hold, including one reported by the inspection itself,
	// ahead of the files and patches.
	recovery := data.Recovery
	blockedRecovery := recovery != nil && (recovery.Hold != "" || recovery.GitOperation != "" || recovery.Unavailable != "")

	var recoveryLines []string
	if pane.load == nil && pane.err == nil {
		wipAction := recovery != nil && recovery.WIPEvidence != ""
		recoveryLines = worktreeRecoveryLines(recovery, (inspection == nil || wipAction) && !newHold && !pane.holdObserved)
		if blockedRecovery {
			lines = append(lines, recoveryLines...)
			recoveryLines = nil
		}
	}
	if inspection == nil && (newHold || pane.holdObserved) {
		lines = append(lines, "Next · Inspect the hold and refresh the evidence after settlement.")
	}
	switch {
	case pane.load != nil:
		lines = append(lines, "Inspecting worktree…")
	case pane.err != nil:
		lines = append(lines, clean(pane.err.Error()))
	case data.Unavailable != "":
		lines = append(lines, clean(data.Unavailable))
	default:
		lines = append(lines, worktreeFileLines(data, width)...)
	}
	if inspection != nil {
		lines = append(lines, acceptanceGuidanceLines(inspection.Acceptance, width)...)
		// A patch can span many screens. Keep the transfer verdict and
		// required case results with the check they qualify.
		lines = append(lines, acceptanceEvidenceLines(inspection)...)
		for _, line := range checkLines(inspection.Check) {
			lines = append(lines, clean(line))
		}
	}

	if data.Path != "" {
		lines = append(lines, "Worktree "+strconv.QuoteToGraphic(data.Path), "Branch "+clean(data.Branch), "Base commit "+clean(data.BaseCommit))
		if data.CurrentBranch != "" && data.CurrentBranch != data.Branch {
			lines = append(lines, "Current branch "+clean(data.CurrentBranch))
		}
	}

	wrapped := strings.Split(ansi.Hardwrap(strings.Join(lines, "\n"), width, true), "\n")
	if pane.load == nil && pane.err == nil && data.Unavailable == "" {
		for _, section := range worktreeChangeSections(data) {
			if section.changes.Patch == "" {
				continue
			}

			wrapped = append(wrapped, s.bold.Render(section.label+" diff"))
			wrapped = append(wrapped, wrapStyled(clean(strings.TrimSuffix(section.changes.Patch, "\n")), width, s.code)...)
			if section.changes.Truncated {
				wrapped = append(wrapped, wrapStyled("Diff exceeds the preview limit", width, s.muted)...)
			}
		}
	}

	lines = append(recoveryLines, m.worktreeEvidenceLines(worker, inspection, blockedRecovery, width)...)
	if len(lines) != 0 {
		wrapped = append(wrapped, strings.Split(ansi.Hardwrap(strings.Join(lines, "\n"), width, true), "\n")...)
	}
	return wrapped
}

func (m model) worktreeEvidenceLines(worker core.Worker, inspection *core.RequestChanges, blockedRecovery bool, width int) []string {
	pane := m.changes
	data := pane.data
	revision := data.Revision
	var lines []string
	if pane.load != nil || pane.err != nil || data.Unavailable != "" || worker.WorktreeHold != "" ||
		blockedRecovery || (pane.inspection != nil && inspection == nil) {
		revision = core.RequestRevision{Unavailable: true}
	}
	test := m.latestTestRun()
	if inspection != nil {
		test = inspection.Test
	} else if test != nil {
		test.Match = test.MatchRevision(revision)
	}
	lines = append(lines, testRunLines(test)...)
	if inspection != nil {
		if test != nil {
			lines = append(lines, "Tested "+evidenceRevision(test.Revision))
		}
		lines = append(lines, acceptanceIdentifierLines(inspection)...)
	}
	for _, line := range m.worktreeReviewLines(worker, revision) {
		lines = append(lines, clean(line))
	}
	if m.decisionInspection.view != decisionDiff && pane.github.input == nil {
		lines = append(lines, m.githubPRLines(width)...)
	}

	return lines
}

func (m model) worktreeReviewLines(worker core.Worker, revision core.RequestRevision) []string {
	if len(worker.RequestIDs) == 0 {
		return nil
	}

	ids := inspectionHistory(worker)
	latest := m.data.Requests[ids[len(ids)-1]]
	reviewed := core.LatestReviewedRequest(ids, func(id string) core.Request { return m.data.Requests[id] })
	latestReviewShown := false
	var lines []string
	if loop := m.correctionLoopFor(latest); loop != nil {
		lines = correctionLines(loop, func(round core.CorrectionRound) []string {
			review := correctionRoundPanel(m.data.Requests[round.WriterRequestID], round)
			if review == nil {
				return nil
			}

			latestReviewShown = latestReviewShown || review == reviewed.Review
			return append(m.reviewPanelLines(review), evidenceMatchLine(review.MatchRevision(revision), "Review"), "")
		})
		lines = append(lines, "")
	}

	if reviewed.Review != nil && !latestReviewShown {
		lines = append(lines, m.reviewPanelLines(reviewed.Review)...)
		lines = append(lines, evidenceMatchLine(reviewed.Review.MatchRevision(revision), "Review"), "")
	}

	return lines
}

type worktreeChangeSection struct {
	label   string
	changes core.ChangeSet
}

// Keep short summaries together so inspection evidence and the first
// patch fit in the same view. A list always starts on its own line.
func worktreeFileLines(data core.WorktreeChanges, width int) []string {
	var lines []string
	canJoin := false
	for _, section := range worktreeChangeSections(data) {
		files := section.changes.Files
		if len(files) > 1 {
			lines = append(lines, section.label)
			for _, file := range files {
				lines = append(lines, "  "+strconv.QuoteToGraphic(file))
			}
			canJoin = false
			continue
		}
		value := "none"
		if len(files) == 1 {
			value = strconv.QuoteToGraphic(files[0])
		}
		summary := section.label + " · " + value
		if canJoin {
			joined := lines[len(lines)-1] + "   " + summary
			if ansi.StringWidth(joined) <= width {
				lines[len(lines)-1] = joined
				continue
			}
		}
		lines = append(lines, summary)
		canJoin = true
	}
	return lines
}

func worktreeChangeSections(data core.WorktreeChanges) []worktreeChangeSection {
	untracked := "Untracked"
	if len(data.Untracked) > 0 {
		untracked += " · names only"
	}
	return []worktreeChangeSection{
		{"Committed", data.Committed},
		{"Staged", data.Staged},
		{"Unstaged", data.Unstaged},
		{untracked, core.ChangeSet{Files: data.Untracked}},
	}
}
