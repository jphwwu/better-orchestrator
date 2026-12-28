package tui

import (
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestF10WithholdsAcceptanceDuringRefreshAndAfterNewRequest(t *testing.T) {
	m := testModel(133, 45)
	w := &m.data.Workers[0]
	w.LatestRequestID, w.Status = "r2", "ready"
	r := m.data.Requests["r2"]
	r.Status = "completed"
	r.Reply = "PASS"
	r.FinishedRevision = core.RequestRevision{Head: "commit", Tree: "tree"}
	r.Check = &core.CheckRun{Revision: r.FinishedRevision, Status: "passed", Commands: []core.CheckCommandResult{{Command: "make verify"}}}
	m.data.Requests["r2"] = r
	inspection := &core.RequestChanges{RequestID: "r2", WorkerID: w.ID, RequestStatus: "completed",
		Worktree: core.WorktreeChanges{Revision: r.FinishedRevision}, FinishedRevision: r.FinishedRevision, Check: r.Check,
		Acceptance: core.Acceptance{Ready: true, CheckMatch: "verified", NextAction: "Confirm test coverage.",
			ExecutionScope: "Local checks may use ignored files.\nGit transfer checks content only.\nNo fresh checkout evidence."}}
	m.changes = &worktreeReview{workerID: w.ID, inspection: inspection}
	narrow := strings.Join(m.worktreeChangesLines(50), "\n")
	if !strings.Contains(narrow, inspection.Acceptance.ExecutionScope) {
		t.Fatal(narrow)
	}
	assertVisibleScope(t, m, inspection.Acceptance)
	visible := func() bool {
		return strings.Contains(strings.Join(m.worktreeChangesLines(120), "\n"), "Acceptance · ready")
	}
	if !visible() {
		t.Fatal("missing acceptance")
	}
	m.changes.load = &worktreeChangesLoad{workerID: w.ID}
	if visible() {
		t.Fatal("refresh kept the previous acceptance")
	}
	m.changes.load = nil
	r.Check = &core.CheckRun{Status: "skipped"}
	m.data.Requests["r2"] = r
	if visible() {
		t.Fatal("changed check kept the previous acceptance")
	}
	r.Check = inspection.Check
	r.Review = &core.Review{Status: "pending"}
	m.data.Requests["r2"] = r
	if visible() {
		t.Fatal("new review kept the previous acceptance")
	}
	r.Review = nil
	m.data.Requests["r2"] = r
	w.LatestRequestID = "r3"
	if visible() {
		t.Fatal("superseded request still ready")
	}
}

func assertVisibleScope(t *testing.T, m model, a core.Acceptance) {
	t.Helper()
	for _, width := range []int{80, 100, 120} {
		m.width, m.height = width, 30
		lines := m.visibleWorktreeChanges(m.geometry().history)
		text := strings.Join(lines, "\n")
		for _, line := range append(strings.Split(a.ExecutionScope, "\n"), a.Blockers...) {
			if !strings.Contains(text, line) {
				t.Fatalf("width %d lacks %q:\n%s", width, line, text)
			}
		}
		if !strings.Contains(strings.Join(lines, ""), a.NextAction) {
			t.Fatalf("width %d lacks the next action:\n%s", width, text)
		}
	}
}

func TestF10ShowsBlockedFreshCheckoutAndNextActionInStandardWindow(t *testing.T) {
	m := testModel(120, 30)
	w := &m.data.Workers[0]
	w.LatestRequestID, w.Status = "r2", "ready"
	r := m.data.Requests["r2"]
	r.Status = "completed"
	r.FinishedRevision = core.RequestRevision{Head: "commit", Tree: "tree"}
	r.Check = &core.CheckRun{Revision: r.FinishedRevision, Status: "failed", Commands: []core.CheckCommandResult{
		{Command: "sh smoke"}, {Command: "sh rate '1'", ExitCode: 1, Case: &core.RequiredCaseResult{Status: "failed"}},
	}}
	m.data.Requests["r2"] = r
	inspection := &core.RequestChanges{RequestID: "r2", WorkerID: w.ID, RequestStatus: "completed",
		Worktree: core.WorktreeChanges{Revision: r.FinishedRevision}, FinishedRevision: r.FinishedRevision, Check: r.Check,
		Transfer: core.TransferEvidence{Match: "verified", HeadTree: "tree", Tree: "tree"},
		Acceptance: core.Acceptance{CheckMatch: "verified", RequiredCases: "failed", Blockers: []string{"required cases failed", "check failed"},
			NextAction:     "Inspect check details in status and run a new checked writer request.",
			ExecutionScope: "Local checks may use ignored files.\nGit transfer checks content only.\nFresh checkout: required cases only (failed)."}}
	m.changes = &worktreeReview{workerID: w.ID, inspection: inspection}
	assertVisibleScope(t, m, inspection.Acceptance)
}

func TestReviewCoverageShowsSourcesApartFromReviewerClaims(t *testing.T) {
	review := &core.Review{Snapshot: "example", Sources: []core.ReviewSource{{ID: "CODING_STANDARDS.md", File: "standards.txt"}}, Reviewers: []core.ReviewerResult{{WorkerID: "reader", Coverage: []core.ReviewClaim{{Source: "CODING_STANDARDS.md", Status: "unchecked", Reason: "Rule unavailable", Line: 2, Quote: "Check both paths"}}}}}
	c := &core.RequestChanges{Review: review}
	for _, lines := range [][]string{acceptanceEvidenceLines(c), testModel(120, 50).reviewPanelLines(review), {review.Report()}} {
		text := strings.Join(lines, "\n")
		for _, part := range []string{"Snapshot source", "CODING_STANDARDS.md", "Reviewer claim", "unchecked", "Rule unavailable", "Check both paths"} {
			if !strings.Contains(text, part) {
				t.Fatalf("missing %q in %s", part, text)
			}
		}
	}
}
