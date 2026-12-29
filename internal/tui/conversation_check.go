package tui

import (
	"slices"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// A difference observed by F10 belongs to one check in one assigned checkout.
// The conversation never uses a cached match as evidence for acceptance.
type conversationCheckTarget struct {
	workerID, requestID string
	worktree            core.Worktree
	revision            core.RequestRevision
}

func (m model) conversationCheckTarget(w core.Worker) conversationCheckTarget {
	target := m.conversationCheckRequest(w)
	check := m.data.Requests[target.requestID].Check
	if target.requestID == "" || check == nil || check.Status != "passed" ||
		check.Revision.Head == "" || check.Revision.Tree == "" {
		return conversationCheckTarget{}
	}
	target.revision = check.Revision
	return target
}

func (m model) conversationCheckRequest(w core.Worker) conversationCheckTarget {
	r := m.data.Requests[w.LatestRequestID]
	_, canceling := m.cancellations[w.ID]
	if m.err != nil || canceling || !hasCountableWorktree(w) ||
		w.Status != "ready" || w.WorktreeHandedTo != "" || w.WorktreeHold != "" ||
		w.LatestRequestID == "" || r.Status != "completed" {
		return conversationCheckTarget{}
	}
	return conversationCheckTarget{workerID: w.ID, requestID: w.LatestRequestID,
		worktree: *w.Worktree}
}

func (m *model) rememberConversationCheckDifference(inspection *core.RequestChanges) {
	target := m.changes.checkTarget
	m.changes.checkTarget = conversationCheckTarget{}
	if !m.hasSelectedWorker() || target != m.conversationCheckTarget(m.data.Workers[m.selected]) ||
		!target.observedDifference(inspection) {
		return
	}
	if m.checkDifferences == nil {
		m.checkDifferences = make(map[string]conversationCheckTarget)
	}
	m.checkDifferences[target.workerID] = target
}

func (target conversationCheckTarget) observedDifference(c *core.RequestChanges) bool {
	if target.requestID == "" || c == nil || c.WorkerID != target.workerID || c.RequestID != target.requestID ||
		c.RequestStatus != "completed" || c.Check == nil || c.Check.Status != "passed" ||
		c.Check.Revision != target.revision || c.Acceptance.CheckMatch != "stale" {
		return false
	}
	w := c.Worktree
	return w.Unavailable == "" && w.Revision.Head != "" && w.Revision.Tree != "" &&
		w.Path != "" && w.Path == target.worktree.Path && w.BaseCommit == target.worktree.BaseCommit &&
		w.Branch != "" && w.Branch == target.worktree.Branch && w.CurrentBranch == w.Branch && w.Recovery != nil &&
		w.Recovery.Hold == "" && w.Recovery.GitOperation == "" && w.Recovery.Unavailable == ""
}

func (m *model) reconcileConversationChecks() {
	for id, target := range m.checkDifferences {
		i := slices.IndexFunc(m.data.Workers, func(w core.Worker) bool { return w.ID == id })
		if i < 0 {
			delete(m.checkDifferences, id)
			continue
		}
		worker := m.data.Workers[i]
		known := m.conversationCheckTarget(worker)
		// Incremental snapshots omit passed checks outside the selected conversation.
		if m.liveView != nil && !m.liveView.HasConversation(id) {
			known = m.conversationCheckRequest(worker)
			known.revision = target.revision
		}
		if target != known {
			delete(m.checkDifferences, id)
		}
	}
}

func (m *model) clearConversationChecks() {
	m.checkDifferences = nil
	if m.changes != nil {
		m.changes.checkTarget = conversationCheckTarget{}
	}
}

func (m model) conversationCheckDiffers(w core.Worker) bool {
	target, observed := m.checkDifferences[w.ID]
	return observed && target == m.conversationCheckTarget(w)
}

func (m model) conversationCheckLines(w core.Worker, requestID string, check *core.CheckRun) []string {
	lines := checkLines(check)
	if check == nil || check.Status != "passed" || w.Role != writingRole {
		return lines
	}

	revision := "Checked revision · unavailable"
	if check.Revision.Head != "" {
		revision = "Checked " + evidenceRevision(check.Revision)
	}
	context := "Current validity unknown"
	switch {
	case m.archive != nil || w.Closed:
		context = "Archived · current validity unknown"
	case w.LatestRequestID != "" && requestID != w.LatestRequestID:
		context = "Newer request · current validity unknown"
	case m.conversationCheckDiffers(w):
		context = "Revision differed at last F10 inspection"
	}
	summary := []string{lines[0] + " · historical", "Request " + oneLine(requestID), revision, context}
	if m.demo == nil && m.archive == nil && hasCountableWorktree(w) && w.WorktreeHandedTo == "" {
		summary = append(summary, "Latest acceptance · F10 then R")
	}
	return append(summary, lines[1:]...)
}
