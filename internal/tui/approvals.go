package tui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

type approvalReview struct {
	approval   core.Approval
	workerID   string
	requestID  string
	offset     int
	submitting bool
	// decision is the decision being submitted.
	decision string
}

type approvalAnswer struct {
	review *approvalReview
	err    error
}

func (m model) selectedApproval() (core.Approval, bool) {
	if !m.hasSelectedWorker() {
		return core.Approval{}, false
	}

	_, _, approval := m.oldestPendingApproval(m.data.Workers[m.selected : m.selected+1])
	return approval, approval.ID != ""
}

func (m model) oldestPendingApproval(workers []core.Worker) (int, string, core.Approval) {
	workerIndex := -1
	var oldestRequest string
	var oldest core.Approval

	for index, worker := range workers {
		for _, requestID := range worker.RequestIDs {
			if !m.decisionRequestMatches(worker, requestID) {
				continue
			}
			for _, approval := range m.data.Requests[requestID].Approvals {
				if approval.State == "pending" && (oldest.ID == "" || approval.Sequence < oldest.Sequence) {
					workerIndex, oldestRequest, oldest = index, requestID, approval
				}
			}
		}
	}

	return workerIndex, oldestRequest, oldest
}

func (m *model) openOldestApproval() bool {
	index, requestID, approval := m.oldestPendingApproval(m.data.Workers)
	if index < 0 {
		return false
	}
	m.openApproval(index, requestID, approval)
	return true
}

func (m model) approvalStillPending() bool {
	if !m.decisionRequestAvailable(m.review.workerID, m.review.requestID) {
		return false
	}

	return slices.ContainsFunc(m.data.Requests[m.review.requestID].Approvals, func(approval core.Approval) bool {
		return approval.ID == m.review.approval.ID && approval.State == "pending"
	})
}

func (m *model) openApproval(index int, requestID string, approval core.Approval) {
	if !m.decisionRequestMatches(m.data.Workers[index], requestID) {
		return
	}
	m.selectWorker(index)
	m.review = &approvalReview{approval: approval, workerID: m.data.Workers[index].ID, requestID: requestID}
	m.approvalError = ""
	m.decisionExpired = ""
}

func (m model) updateReview(action string) (tea.Model, tea.Cmd) {
	view := m.review
	switch action {
	case "esc":
		if !view.submitting {
			m.review = nil
			m.returnFromDecision()
		}
	case "pgup":
		view.offset = max(0, view.offset-m.reviewHeight())
	case "pgdown":
		view.offset = min(max(0, len(m.reviewLines())-m.reviewHeight()), view.offset+m.reviewHeight())
	case core.DecisionAllow, core.DecisionDeny, core.DecisionAllowForWorker, core.DecisionTrustRepository:
		if view.submitting {
			return m, nil
		}
		decision := action
		switch {
		case action == core.DecisionAllowForWorker && view.approval.Grant == "",
			action == core.DecisionTrustRepository && view.approval.TrustedCommands == nil:
			return m, nil
		case action != core.DecisionDeny && !m.canAllow(len(m.reviewLines())):
			return m, nil
		}
		view.submitting, view.decision = true, decision
		return m, func() tea.Msg {
			if m.client == nil {
				return approvalAnswer{review: view, err: errors.New("session is unavailable")}
			}
			ctx, cancel := context.WithTimeout(m.ctx, 2*time.Second)
			defer cancel()
			err := m.client.DecideApprovalForRequest(ctx, view.workerID, view.requestID, view.approval.ID, decision)
			return approvalAnswer{review: view, err: err}
		}
	}
	return m, nil
}

// reviewHeight is the number of detail lines a review dialog shows at once.
func (m model) reviewHeight() int { return max(1, m.geometry().body.h-2) }

func (m model) reviewWidth() int { return max(1, m.geometry().body.w-4) }

func (m model) canAllow(lines int) bool {
	return m.height >= 6 && m.width >= 12 && m.review.offset+m.reviewHeight() >= lines
}

// reviewLines are the lines of the review dialog: the worker and its
// project, then the step as the Inbox card quotes it.
func (m model) reviewLines() []string {
	width := m.reviewWidth()
	return append(m.approvalTargetLines(m.review.workerID, width), m.approvalLines(m.review.approval, m.review.workerID, width)...)
}

// approvalTargetLines name the worker that asks and its project, so a review
// shows whose approval it decides even when the table marks another worker
// or two workers share a name.
func (m model) approvalTargetLines(workerID string, width int) []string {
	s := m.theme()
	index := slices.IndexFunc(m.data.Workers, func(worker core.Worker) bool { return worker.ID == workerID })
	if index < 0 {
		return approvalField(s, "Worker", oneLine(workerID), s.bold, width)
	}

	worker := m.data.Workers[index]
	lines := approvalField(s, "Worker", oneLine(worker.DisplayName()), s.bold, width)
	if project := projectLabel(worker); project != "" {
		lines = append(lines, approvalField(s, "Project", strconv.QuoteToGraphic(project), s.text, width)...)
	}
	return lines
}

// projectLabel is the worker's repository with the home directory written as
// ~: readable, and distinct for two projects whose workers share a name. It is
// untrusted text, so callers quote or clean it.
func projectLabel(worker core.Worker) string {
	path := worker.Repository
	if path == "" {
		return ""
	}

	path = filepath.Clean(path)
	home, err := os.UserHomeDir()
	if err != nil || home == "" || home == "/" {
		return path
	}
	home = filepath.Clean(home)
	if path == home {
		return "~"
	}
	if rest, ok := strings.CutPrefix(path, home+string(filepath.Separator)); ok {
		return "~" + string(filepath.Separator) + rest
	}

	return path
}

// approvalField is one labelled field of an approval, wrapped at width with
// its label on the first line.
func approvalField(s *theme, label, value string, style lipgloss.Style, width int) []string {
	var lines []string
	for index, part := range strings.Split(ansi.Hardwrap(label+" "+value, width, true), "\n") {
		if index == 0 && strings.HasPrefix(part, label+" ") {
			part = s.muted.Bold(true).Render(label) + " " + style.Render(strings.TrimPrefix(part, label+" "))
		} else {
			part = style.Render(part)
		}
		lines = append(lines, part)
	}

	return lines
}

// clipPurpose shortens the purpose that opens the lines of approvalLines to
// one line when it would leave the rights no line of the shown ones, so a cut
// card names both. The review keeps the whole purpose.
func clipPurpose(s *theme, lines []string, a core.Approval, width, shown int) []string {
	const label = "Purpose"
	value := strconv.QuoteToGraphic(a.Purpose)
	purpose := len(approvalField(s, label, value, s.text, width))
	if purpose < 2 || purpose < shown {
		return lines
	}

	clipped := approvalField(s, label, ansi.Truncate(value, max(1, width-len(label)-1), "…"), s.text, width)
	if len(clipped) != 1 {
		return lines
	}
	return slices.Concat(clipped, lines[purpose:])
}

// approvalLines quotes the step of an approval the way the review shows it,
// wrapped at width: purpose and rights first, the technical IDs last. The
// Inbox's approval card shows the same lines, so a card and the dialog agree
// on what the step is; the card's title names the worker and its project.
func (m model) approvalLines(a core.Approval, workerID string, width int) []string {
	s := m.theme()

	// Quote terminal control codes and bidirectional formatting characters so
	// the user can review the literal operation safely.
	quote := strconv.QuoteToGraphic
	var lines []string
	field := func(label, value string, style lipgloss.Style) {
		lines = append(lines, approvalField(s, label, value, style, width)...)
	}
	field("Purpose", quote(a.Purpose), s.text)
	field("Rights", quote(a.Rights), s.warning)
	field("Operation", a.Kind, s.bold)
	if a.Kind == "command" || a.Kind == runtime.HostSandboxDenialKind {
		field("Command", quote(a.Command), s.bold)
		field("Directory", quote(a.Cwd), s.text)
	}
	for _, denial := range a.Denials {
		field("Denied", quote(denial), s.failure)
	}
	if a.Grant != "" {
		lines = append(lines, "")
		field("Pattern", quote(a.Grant), s.bold)
		field("For this worker", quote(a.GrantRights), s.warning)
	} else if a.NoGrant != "" {
		lines = append(lines, "")
		field("No pattern", "only allow once: "+quote(a.NoGrant), s.muted)
	}
	if list := a.TrustedCommands; list != nil {
		lines = append(lines, "")
		field("Trusted commands", quote(list.Path)+" of "+quote(list.Repository)+", from the worktree's base commit", s.text)
		for _, pattern := range list.Patterns {
			field("  Pattern", quote(pattern), s.bold)
		}
		for _, ignored := range list.Ignored {
			field("  Ignored", quote(ignored), s.muted)
		}
		field("Digest", quote(list.Digest), s.text)
		field("Trusting them", "lets every "+list.Runtime.Label()+" writing worker of this repository run matching commands at the "+
			"worktree root without asking, until the list changes, with the rights described above. Only trust it if you "+
			"trust these workers' code like your own. Workers of other runtimes ask for their own confirmation", s.warning)
	}
	if a.Kind == "web fetch" {
		field("URL", quote(a.Command), s.bold)
	}
	for _, change := range a.Changes {
		lines = append(lines, "")
		field(change.Kind.Type, quote(change.Path), s.bold)
		if change.Kind.MovePath != "" {
			field("Move to", quote(change.Kind.MovePath), s.text)
		}
		for _, line := range strings.Split(change.Diff, "\n") {
			style := s.code
			switch {
			case strings.HasPrefix(line, "+"):
				style = s.success
			case strings.HasPrefix(line, "-"):
				style = s.failure
			}
			for _, part := range strings.Split(ansi.Hardwrap(quote(line), width, true), "\n") {
				lines = append(lines, style.Render(part))
			}
		}
	}

	// The IDs bind the decision to this approval; they come right above the
	// decision keys, which appear only at the end of the review.
	field("Approval", oneLine(a.ID), s.muted)
	field("Worker ID", oneLine(workerID), s.muted)
	return lines
}
