package tui

import (
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestF10RequiresFreshEvidenceAfterObservingAWorktreeHold(t *testing.T) {
	m := testModel(160, 45)
	w := &m.data.Workers[0]
	w.LatestRequestID, w.Status = "r2", "ready"
	w.Worktree = &core.Worktree{Path: "/src/api", Branch: "writer"}
	r := m.data.Requests["r2"]
	r.Status = "completed"
	r.FinishedRevision = core.RequestRevision{Head: "head", Tree: "tree"}
	m.data.Requests["r2"] = r
	recovery := &core.WorktreeRecovery{Path: w.Worktree.Path, Branch: w.Worktree.Branch, Head: "head"}
	data := core.WorktreeChanges{Path: recovery.Path, Branch: recovery.Branch, Revision: r.FinishedRevision, Recovery: recovery}
	inspection := &core.RequestChanges{RequestID: "r2", WorkerID: w.ID, RequestStatus: r.Status,
		Worktree: data, FinishedRevision: r.FinishedRevision,
		Acceptance: core.Acceptance{Ready: true, NextAction: "Confirm test coverage."}}
	m.changes = &worktreeReview{workerID: w.ID, data: data, inspection: inspection}
	view := func() string { return strings.Join(m.worktreeChangesLines(150), "\n") }
	if !strings.Contains(view(), "Acceptance · ready") {
		t.Fatal("fresh inspection unavailable")
	}

	w.WorktreeHold = "earlier process is unconfirmed"
	m.applySnapshot(m.data)
	if text := view(); !strings.Contains(text, w.WorktreeHold) || strings.Contains(text, "Acceptance · ready") {
		t.Fatalf("held worktree:\n%s", text)
	}
	w.WorktreeHold = ""
	m.applySnapshot(m.data)
	if text := view(); !strings.Contains(text, "R refresh") || strings.Contains(text, "Acceptance · ready") {
		t.Fatalf("earlier evidence resurfaced after settlement:\n%s", text)
	}
}
