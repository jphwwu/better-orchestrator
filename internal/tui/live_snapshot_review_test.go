package tui

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestOldestApprovalOpensFromTheOtherSessionsCachedSummary(t *testing.T) {
	m := oldestApprovalInOtherSession(true)
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyF5})
	m = next.(model)
	if m.current != "b" || m.review == nil || m.review.approval.ID != "approval-other" {
		t.Fatal("F5 did not open the cached approval in the other session")
	}
}

func TestOldestApprovalExpiresOnTheFirstUnchangedAnswer(t *testing.T) {
	m := oldestApprovalInOtherSession(false)
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyF5})
	m = next.(model)
	next, _ = m.Update(snapshotMessage{sessionID: "b", unchanged: true})
	m = next.(model)

	// A later refresh brings a new approval after the user chose a worker.
	m.selectWorker(0)
	data := oldestApprovalInOtherSession(true).sessions[1].data
	next, _ = m.Update(snapshotMessage{sessionID: "b", data: data})
	if next.(model).review != nil {
		t.Fatal("an earlier F5 opened a review after an unchanged answer")
	}
}

func oldestApprovalInOtherSession(cached bool) model {
	m := testModel(160, 24)
	m.tabSelections = map[string]sessionSelection{
		"b": {workerID: "other", focus: workerListSelection{kind: sectionRow}},
	}
	request := core.Request{Status: "working"}
	if cached {
		request.Approvals = []core.Approval{shortApproval("approval-other", 1)}
	}
	m.sessions[1].data = core.Snapshot{
		Workers:  []core.Worker{{ID: "other", Status: "awaiting approval", RequestIDs: []string{"other-request"}}},
		Requests: map[string]core.Request{"other-request": request},
	}
	return m
}
