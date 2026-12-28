package tui

import (
	"fmt"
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

func acceptanceStatusLines(c *core.RequestChanges) []string {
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
	return []string{
		"Acceptance · " + state + " · Request " + oneLine(c.RequestID) + " · " + oneLine(c.RequestStatus),
		"Writer tests " + oneLine(tests) + " · Required cases " + oneLine(cases),
		"Check " + oneLine(check) + " · Review " + oneLine(review),
	}
}

func acceptanceGuidanceLines(a core.Acceptance, width int) []string {
	var lines []string
	if a.ExecutionScope != "" {
		lines = append(lines, strings.Split(clean(a.ExecutionScope), "\n")...)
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
	return lines
}

func acceptanceEvidenceLines(c *core.RequestChanges) []string {
	lines := []string{"Current " + evidenceRevision(c.Worktree.Revision)}
	if c.Transfer.Match != "" {
		transfer := "Transfer · " + oneLine(c.Transfer.Match) + " · HEAD tree " + shortEvidenceID(c.Transfer.HeadTree)
		if c.Transfer.Tree != c.Transfer.HeadTree || c.Transfer.Match != "verified" {
			transfer += " · HEAD + patches tree " + shortEvidenceID(c.Transfer.Tree)
		}
		lines = append(lines, transfer)
	}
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

func acceptanceIdentifierLines(c *core.RequestChanges) []string {
	lines := appendFullRevision(nil, "Current", c.Worktree.Revision)
	lines = appendFullRevision(lines, "Finished", c.FinishedRevision)
	if c.Check != nil {
		lines = appendFullRevision(lines, "Checked", c.Check.Revision)
	}
	if c.Test != nil {
		lines = appendFullRevision(lines, "Tested", c.Test.Revision)
	}
	if c.Review != nil {
		lines = appendFullRevision(lines, "Review snapshot", c.Review.Revision)
	}
	if len(c.Transfer.HeadTree) > evidenceIDPrefix {
		lines = append(lines, "Transfer HEAD tree "+oneLine(c.Transfer.HeadTree))
	}
	if c.Transfer.Tree != c.Transfer.HeadTree && len(c.Transfer.Tree) > evidenceIDPrefix {
		lines = append(lines, "Transfer HEAD + patches tree "+oneLine(c.Transfer.Tree))
	}
	return lines
}

const evidenceIDPrefix = 12

func appendFullRevision(lines []string, label string, r core.RequestRevision) []string {
	if r.Unavailable {
		return lines
	}
	for _, field := range []struct{ name, value string }{
		{"HEAD", r.Head}, {"tree", r.Tree}, {"changes", r.Changes},
	} {
		if len(field.value) > evidenceIDPrefix {
			lines = append(lines, label+" "+field.name+" "+oneLine(field.value))
		}
	}
	return lines
}

func firstFailedCheckLine(check *core.CheckRun) string {
	if check == nil {
		return ""
	}
	for _, command := range check.Commands {
		if !command.Failed() {
			continue
		}
		label := "✕ " + oneLine(command.Command)
		if command.Case != nil && !command.TimedOut {
			return fmt.Sprintf("%s · Fresh checkout case failed (exit %d)", label, command.ExitCode)
		}
		if command.Case != nil {
			label += " · Fresh checkout"
		}
		return label + " · " + command.Outcome()
	}
	return ""
}

func shortEvidenceID(id string) string {
	if id == "" {
		return "unknown"
	}
	return oneLine(id[:min(len(id), evidenceIDPrefix)])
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
