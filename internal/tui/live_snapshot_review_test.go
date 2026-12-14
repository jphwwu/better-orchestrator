package tui

import (
	"path/filepath"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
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

func TestOldestApprovalExpiresWhenAnEarlierRefreshOfTheSameSessionWasCanceled(t *testing.T) {
	m := oldestApprovalInOtherSession(false)
	m.ctx = t.Context()
	m.client = local.UserClientFor(local.SessionInfo{StateDir: t.TempDir()})
	m.liveView = &local.SnapshotView{Data: m.data}
	m.sessions[0].client, m.sessions[0].data, m.sessions[0].view = m.client, m.data, m.liveView
	m.sessions[1].client = local.UserClientFor(local.SessionInfo{StateDir: t.TempDir()})
	m.sessions[1].view = &local.SnapshotView{Data: m.sessions[1].data}

	next, first := m.Update(tea.KeyMsg{Type: tea.KeyTab})
	if first == nil {
		t.Fatal("switching to the other session did not start a refresh")
	}
	next, _ = next.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	next, _ = next.Update(tea.KeyMsg{Type: tea.KeyF5})
	next, _ = next.Update(first())
	m = next.(model)

	data := oldestApprovalInOtherSession(true).sessions[1].data
	next, _ = m.Update(snapshotMessage{sessionID: "b", client: m.client, data: data})
	if next.(model).review != nil {
		t.Fatal("F5 opened a review after the first answer from its session was canceled")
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

func TestRefreshCommandCanRunWhileCtrlOTogglesToolOutput(t *testing.T) {
	m := testModel(160, 24)
	m.ctx = t.Context()
	m.client = local.UserClientFor(local.SessionInfo{StateDir: t.TempDir()})
	group := core.ToolGroup{TurnID: "turn", ItemID: "step", Kind: "exec"}
	request := m.data.Requests["r2"]
	request.ToolGroups = []core.ToolGroup{group}
	m.data.Requests["r2"] = request
	key := groupKey("w1", "r2", group)
	m.focusedGroups["w1"], m.expandedGroups[key] = key, true

	next, cmd := m.Update(refreshMessage{})
	m = next.(model)
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	for range 101 {
		next, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlO})
		m = next.(model)
	}
	if _, ok := (<-done).(snapshotMessage); !ok {
		t.Fatal("the refresh did not run")
	}
	if m.expandedGroups[key] {
		t.Fatal("Ctrl+O did not fold the group")
	}
}

func TestCancelConfirmsAHeldCorrectionFromTheWorkerSummary(t *testing.T) {
	m := testModel(160, 24)
	m.data.Workers[0].Status = "ready"
	m.data.Workers[0].InCorrectionLoop = true
	m.data.Requests["r2"] = core.Request{Status: "completed"}
	m.liveView = &local.SnapshotView{Data: m.data}

	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlK})
	m = next.(model)
	if m.closeConfirmation == nil || !m.closeConfirmation.cancel || len(m.cancellations) != 0 {
		t.Fatal("Ctrl+K did not wait for confirmation of the held correction")
	}
}

func TestUnchangedRefreshCountsWorktreesRevealedByF12(t *testing.T) {
	m := testModel(160, 24)
	common, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m.client = &local.Client{}
	m.scope = &local.RepositoryScope{CommonDir: common}
	raw := core.Snapshot{Workers: []core.Worker{
		{ID: "inside", Worktree: &core.Worktree{CommonDir: common}},
		{ID: "outside", Role: "writing", Worktree: &core.Worktree{Branch: "worker_outside"}},
	}}
	m.liveView = &local.SnapshotView{Data: raw}
	m.sessions[0].client, m.sessions[0].data = m.client, raw
	m.allTabs = m.sessions
	m.applySnapshot(raw)
	if len(m.data.Workers) != 1 {
		t.Fatalf("scope did not hide the outside worker: %v", workerIDs(m))
	}

	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyF12})
	m = next.(model)
	next, _ = m.Update(snapshotMessage{sessionID: m.current, client: m.client, unchanged: true})
	if !next.(model).countLoads["outside"] {
		t.Fatal("the worktree revealed by F12 was not counted on an unchanged refresh")
	}
}
