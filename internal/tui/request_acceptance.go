package tui

import (
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

// A live snapshot can replace a panel on an already finished request while
// F10 is open. Retire the earlier assessment until the next inspection.
func (m model) currentInspection(w core.Worker, c *core.RequestChanges) bool {
	r := m.data.Requests[w.LatestRequestID]
	if w.ID != c.WorkerID || w.LatestRequestID != c.RequestID || r.Status != c.RequestStatus ||
		r.FinishedRevision != c.FinishedRevision || (c.Acceptance.Ready && w.Status != "ready") {
		return false
	}
	if (r.Check == nil) != (c.Check == nil) || (r.Check != nil &&
		(r.Check.Status != c.Check.Status || r.Check.Revision != c.Check.Revision)) {
		return false
	}
	review := core.LatestReviewedRequest(inspectionHistory(w), func(id string) core.Request { return m.data.Requests[id] }).Review
	if review == nil || c.Review == nil {
		return review == c.Review
	}
	return review.WriterRequestID == c.Review.WriterRequestID && review.ReviewerRequestID == c.Review.ReviewerRequestID &&
		review.Snapshot == c.Review.Snapshot && review.Status == c.Review.Status && review.Revision == c.Review.Revision
}

// An interrupt may have been submitted after the request at the end of the queue.
func inspectionHistory(w core.Worker) []string {
	if i := slices.Index(w.RequestIDs, w.LatestRequestID); i >= 0 {
		return w.RequestIDs[:i+1]
	}
	return w.RequestIDs
}

func acceptanceLines(c *core.RequestChanges, width int) []string {
	a := c.Acceptance
	state := "blocked"
	if a.Ready {
		state = "ready for manual decision"
	}
	check, review := "missing", "not requested"
	if c.Check != nil {
		check = c.Check.Status + " (revision " + a.CheckMatch + ")"
	}
	if a.ReviewRequired {
		review = "missing"
		if c.Review != nil {
			review = c.Review.Status
			if a.ReviewVerified {
				review += " (verified)"
			} else if c.Review.Status != "pending" {
				review += " (unverified)"
			}
		}
	}
	tests := "not observed"
	if c.Test != nil {
		tests = c.Test.Result + " (" + c.Test.Match + ")"
	}
	cases := a.RequiredCases
	if cases == "" {
		cases = "unavailable"
	}
	lines := []string{
		"Acceptance · " + state + " · Request " + oneLine(c.RequestID) + " · " + oneLine(c.RequestStatus),
		"Writer tests " + oneLine(tests) + " · Required cases " + oneLine(cases),
		"Check " + oneLine(check) + " · Review " + oneLine(review) + " · Current " + evidenceRevision(c.Worktree.Revision),
	}
	if a.ExecutionScope != "" {
		lines = append(lines, strings.Split(clean(a.ExecutionScope), "\n")...)
	}
	if c.Transfer.Match != "" {
		transfer := "Transfer · " + oneLine(c.Transfer.Match) + " · HEAD tree " + shortEvidenceID(c.Transfer.HeadTree)
		if c.Transfer.Tree != c.Transfer.HeadTree || c.Transfer.Match != "verified" {
			transfer += " · HEAD + patches tree " + shortEvidenceID(c.Transfer.Tree)
		}
		lines = append(lines, transfer)
	}
	// Keep each reason together when it fits on a line of its own.
	for i, reason := range a.Blockers {
		part := oneLine(reason)
		if i > 0 {
			joined := lines[len(lines)-1] + " · " + part
			if ansi.StringWidth(joined) <= width {
				lines[len(lines)-1] = joined
				continue
			}
		}
		lines = append(lines, part)
	}
	lines = append(lines, "Next · "+oneLine(a.NextAction))
	if c.Check != nil {
		lines = append(lines, "Checked "+evidenceRevision(c.Check.Revision)+" · Finished "+evidenceRevision(c.FinishedRevision))
	} else if c.FinishedRevision != c.Worktree.Revision {
		lines = append(lines, "Finished "+evidenceRevision(c.FinishedRevision))
	}
	if c.Review != nil {
		lines = append(lines, "Review snapshot "+evidenceRevision(c.Review.Revision))
		for _, line := range c.Review.CoverageLines() {
			lines = append(lines, oneLine(line))
		}
		for _, member := range c.Review.Reviewers {
			lines = append(lines, "Reviewer "+oneLine(member.WorkerID)+" · Request "+oneLine(member.RequestID))
		}
	}
	return lines
}

func shortEvidenceID(id string) string {
	if id == "" {
		return "unknown"
	}
	return oneLine(id[:min(len(id), 12)])
}

func evidenceRevision(r core.RequestRevision) string {
	if r.Unavailable {
		return "unavailable"
	}
	tree := shortEvidenceID(r.Tree)
	if r.TreeUnavailable {
		tree = "unavailable"
	}
	text := "HEAD " + shortEvidenceID(r.Head) + " tree " + tree
	if r.Changes != "" {
		text += " changes " + shortEvidenceID(r.Changes)
	}
	return text
}
