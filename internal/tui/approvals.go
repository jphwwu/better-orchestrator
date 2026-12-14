package tui

import (
	"context"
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
	offset     int
	submitting bool
	// decision is the decision being submitted.
	decision string
}

type approvalAnswer struct {
	approvalID string
	err        error
}

func (m model) selectedApproval() (core.Approval, bool) {
	if !m.hasSelectedWorker() {
		return core.Approval{}, false
	}

	_, approval := m.oldestPendingApproval(m.data.Workers[m.selected : m.selected+1])
	return approval, approval.ID != ""
}

func (m model) oldestPendingApproval(workers []core.Worker) (int, core.Approval) {
	workerIndex := -1
	var oldest core.Approval

	for index, worker := range workers {
		for _, requestID := range worker.RequestIDs {
			for _, approval := range m.data.Requests[requestID].Approvals {
				if approval.State == "pending" && (oldest.ID == "" || approval.Sequence < oldest.Sequence) {
					workerIndex, oldest = index, approval
				}
			}
		}
	}

	return workerIndex, oldest
}

func (m *model) openOldestApproval() bool {
	index, approval := m.oldestPendingApproval(m.data.Workers)
	if index < 0 {
		return false
	}
	m.openApproval(index, approval)
	return true
}

func (m model) approvalStillPending() bool {
	if len(m.data.Workers) == 0 || m.data.Workers[m.selected].ID != m.review.workerID {
		return false
	}
	for _, requestID := range m.data.Workers[m.selected].RequestIDs {
		for _, approval := range m.data.Requests[requestID].Approvals {
			if approval.ID == m.review.approval.ID && approval.State == "pending" {
				return true
			}
		}
	}

	return false
}

func (m *model) openApproval(index int, approval core.Approval) {
	m.selectWorker(index)
	m.review = &approvalReview{approval: approval, workerID: m.data.Workers[index].ID}
	m.approvalError = ""
}

func (m model) updateReview(action string) (tea.Model, tea.Cmd) {
	view := m.review
	switch action {
	case "esc":
		if !view.submitting {
			m.review = nil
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
			ctx, cancel := context.WithTimeout(m.ctx, 2*time.Second)
			defer cancel()
			err := m.client.DecideApproval(ctx, view.approval.ID, decision)
			return approvalAnswer{approvalID: view.approval.ID, err: err}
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

func (m model) reviewLines() []string {
	return m.approvalLines(m.review.approval, m.review.workerID, m.reviewWidth())
}

// approvalLines quotes the step of an approval the way the review shows it,
// wrapped at width. The Inbox's approval card shows the same lines, so a card
// and the dialog agree on what the step is.
func (m model) approvalLines(a core.Approval, workerID string, width int) []string {
	s := m.theme()

	// Quote terminal control codes and bidirectional formatting characters so
	// the user can review the literal operation safely.
	quote := strconv.QuoteToGraphic
	var lines []string
	field := func(label, value string, style lipgloss.Style) {
		for index, part := range strings.Split(ansi.Hardwrap(label+" "+value, width, true), "\n") {
			if index == 0 && strings.HasPrefix(part, label+" ") {
				part = s.muted.Bold(true).Render(label) + " " + style.Render(strings.TrimPrefix(part, label+" "))
			} else {
				part = style.Render(part)
			}
			lines = append(lines, part)
		}
	}
	field("Worker", workerID, s.text)
	field("Approval", a.ID, s.warning)
	field("Operation", a.Kind, s.bold)
	field("Purpose", quote(a.Purpose), s.text)
	field("Rights", quote(a.Rights), s.warning)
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
	return lines
}
