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
		Acceptance: core.Acceptance{Ready: true, CheckMatch: "verified", NextAction: "Confirm test coverage."}}
	m.changes = &worktreeReview{workerID: w.ID, inspection: inspection}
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

func TestReviewCoverageShowsSourcesApartFromReviewerClaims(t *testing.T) {
	review := &core.Review{Snapshot: "example", Sources: []core.ReviewSource{{ID: "CODING_STANDARDS.md", File: "standards.txt"}}, Reviewers: []core.ReviewerResult{{WorkerID: "reader", Coverage: []core.ReviewClaim{{Source: "CODING_STANDARDS.md", Status: "unchecked", Reason: "Rule unavailable", Line: 2, Quote: "Check both paths"}}}}}
	c := &core.RequestChanges{Review: review}
	for _, lines := range [][]string{acceptanceLines(c, 120), testModel(120, 50).reviewPanelLines(review), {review.Report()}} {
		text := strings.Join(lines, "\n")
		for _, part := range []string{"Snapshot source", "CODING_STANDARDS.md", "Reviewer claim", "unchecked", "Rule unavailable", "Check both paths"} {
			if !strings.Contains(text, part) {
				t.Fatalf("missing %q in %s", part, text)
			}
		}
	}
}
