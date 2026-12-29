package tui

import (
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func checkedConversation() (model, core.RequestChanges) {
	m := testModel(105, 30)
	m.client = &local.Client{}
	w := &m.data.Workers[0]
	w.LatestRequestID, w.RequestIDs, w.Status = "r1", []string{"r1"}, "ready"
	w.Worktree = &core.Worktree{Path: "/src/api-worker", Branch: "worker", BaseCommit: "base"}
	r := m.data.Requests["r1"]
	r.FinishedRevision = core.RequestRevision{Head: "checked-head", Tree: "checked-tree"}
	r.Check = &core.CheckRun{Status: "passed", Revision: r.FinishedRevision,
		Commands: []core.CheckCommandResult{{Command: "make verify"}}}
	m.data.Requests["r1"] = r
	inspection := core.RequestChanges{WorkerID: w.ID, RequestID: r.RequestID, RequestStatus: r.Status,
		FinishedRevision: r.FinishedRevision, Check: r.Check, Acceptance: core.Acceptance{CheckMatch: "stale"},
		Worktree: core.WorktreeChanges{Path: w.Worktree.Path, Branch: w.Worktree.Branch,
			BaseCommit: w.Worktree.BaseCommit, CurrentBranch: w.Worktree.Branch, Recovery: &core.WorktreeRecovery{},
			Revision: core.RequestRevision{Head: "new-head", Tree: "new-tree"}},
	}
	return m, inspection
}

func TestConversationPassedCheckShowsHistoryAndAcceptancePath(t *testing.T) {
	m, _ := checkedConversation()
	for _, size := range [][2]int{{80, 24}, {105, 30}} {
		m.width, m.height = size[0], size[1]
		for _, want := range []string{"Check · passed · historical", "Request r1",
			"HEAD checked-head tree checked-tree", "Current validity unknown",
			"Latest acceptance · F10 then R", "make verify · exit 0"} {
			find(t, m, want)
		}
	}
	r := m.data.Requests["r1"]
	r.Check = &core.CheckRun{Status: "passed"} // An older record still shows the outcome.
	m.data.Requests["r1"] = r
	find(t, m, "Checked revision · unavailable")
}

func TestConversationUsesOnlyAnIdentifiedF10Difference(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*worktreeChangesMessage)
		want string
	}{
		{name: "identified difference", want: "Revision differed at last F10 inspection"},
		{name: "matching revision", edit: func(msg *worktreeChangesMessage) { msg.inspection.Acceptance.CheckMatch = "verified" }},
		{name: "missing comparison", edit: func(msg *worktreeChangesMessage) { msg.inspection.Acceptance.CheckMatch = "" }},
		{name: "missing current tree", edit: func(msg *worktreeChangesMessage) { msg.inspection.Worktree.Revision.Tree = "" }},
		{name: "older service", edit: func(msg *worktreeChangesMessage) { msg.inspection = &core.RequestChanges{} }},
		{name: "another request", edit: func(msg *worktreeChangesMessage) { msg.inspection.RequestID = "r2" }},
		{name: "another worker", edit: func(msg *worktreeChangesMessage) { msg.inspection.WorkerID = "w2" }},
		{name: "another check", edit: func(msg *worktreeChangesMessage) {
			check := *msg.inspection.Check
			check.Revision.Tree = "other-check"
			msg.inspection.Check = &check
		}},
		{name: "another branch", edit: func(msg *worktreeChangesMessage) { msg.inspection.Worktree.CurrentBranch = "other" }},
		{name: "error", edit: func(msg *worktreeChangesMessage) { msg.err = errors.New("inspection failed") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, inspection := checkedConversation()
			m = shortcut(m, tea.KeyF10)
			msg := worktreeChangesMessage{load: m.changes.load, data: inspection.Worktree, inspection: &inspection}
			want := tc.want
			if tc.edit != nil {
				tc.edit(&msg)
				want = "Current validity unknown"
			}
			m = deliver(m, msg)
			m = shortcut(m, tea.KeyEsc)
			find(t, m, "Check · passed · historical")
			find(t, m, want)
			if strings.Contains(m.View(), "ready for manual decision") {
				t.Fatal("conversation showed an acceptance decision")
			}
		})
	}
}

func TestConversationDiscardsAbandonedAndSupersededInspections(t *testing.T) {
	m, inspection := checkedConversation()
	m = shortcut(m, tea.KeyF10)
	reply := worktreeChangesMessage{load: m.changes.load, data: inspection.Worktree, inspection: &inspection}
	m = deliver(m, reply)
	m = shortcut(m, tea.KeyEsc)
	find(t, m, "Revision differed at last F10 inspection")

	m = shortcut(m, tea.KeyF10)
	reply.load = m.changes.load
	m = typeText(m, "r")
	m = deliver(m, reply) // A superseded response while a refresh is waiting.
	m = shortcut(m, tea.KeyEsc)
	m = deliver(m, reply)
	find(t, m, "Current validity unknown")

	m = shortcut(m, tea.KeyF10)
	reply.load = m.changes.load
	snapshot := withRequests(m)
	snapshot.Workers[0].Status = "canceling"
	m.applySnapshot(snapshot)
	snapshot = withRequests(m)
	snapshot.Workers[0].Status = "ready"
	m.applySnapshot(snapshot)
	m = deliver(m, reply)
	m = shortcut(m, tea.KeyEsc)
	find(t, m, "Current validity unknown")
}

func TestConversationSeparatesAnEarlierCheckAndArchiveFromLiveAcceptance(t *testing.T) {
	m, inspection := checkedConversation()
	m = shortcut(m, tea.KeyF10)
	m = deliver(m, worktreeChangesMessage{load: m.changes.load, data: inspection.Worktree, inspection: &inspection})
	m = shortcut(m, tea.KeyEsc)
	snapshot := withRequests(m)
	w := &snapshot.Workers[0]
	w.LatestRequestID, w.RequestIDs = "r2", []string{"r1", "r2"}
	m.applySnapshot(snapshot)
	find(t, m, "Newer request · current validity unknown")
	find(t, m, "Check · passed · historical")
	if len(m.checkDifferences) != 0 {
		t.Fatal("follow-up kept the earlier observation")
	}

	archived := m.data.Workers[0]
	archived.Closed = true
	m.archive = &archiveView{reading: true, workers: []local.ArchivedWorker{
		{ArchivedConversation: core.ArchivedConversation{Worker: archived, Requests: m.data.Requests}},
	}}
	find(t, m, "Archived · current validity unknown")
	find(t, m, "Check · passed · historical")
	if strings.Contains(m.View(), "Latest acceptance · F10 then R") {
		t.Fatal("archive offered live F10 acceptance")
	}
}

func TestConversationDropsObservedDifferenceOnServiceSnapshotReset(t *testing.T) {
	m, inspection := checkedConversation()
	m = shortcut(m, tea.KeyF10)
	m = deliver(m, worktreeChangesMessage{load: m.changes.load, data: inspection.Worktree, inspection: &inspection})
	m = shortcut(m, tea.KeyEsc)
	find(t, m, "Revision differed at last F10 inspection")
	m = deliver(m, snapshotMessage{sessionID: m.current, client: m.client, data: m.data,
		view: &local.SnapshotView{Data: m.data, Reset: true}})
	if len(m.checkDifferences) != 0 {
		t.Fatal("snapshot reset kept an observation from the previous service")
	}
}
