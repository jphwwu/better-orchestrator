package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func (m model) reviewPanelLines(review *core.Review) []string {
	revision := review.Revision.Head
	if revision == "" || review.Revision.Unavailable {
		revision = "unavailable"
	} else if review.Revision.Changes != "" {
		revision += " + changes " + review.Revision.Changes
	}

	writer := "Writer " + review.WriterRequestID
	if len(review.Reviewers) == 0 && review.ReviewerRequestID != "" {
		writer += " · Reviewer " + review.ReviewerRequestID + " · focus general"
	}

	lines := []string{"Independent review · " + review.Status, "Reviewed revision " + revision, writer}
	if review.CaptureError != "" {
		lines = append(lines, review.CaptureError)
	}
	for _, file := range review.BinaryFilesNotRead {
		lines = append(lines, file.Report())
	}

	for index, reviewer := range review.Reviewers {
		lines = append(lines, fmt.Sprintf("Reviewer %d · %s · %s · %s · %s", index+1,
			reviewer.Runtime, cmp.Or(oneLine(reviewer.Model), "default"), cmp.Or(reviewer.Focus, "general"), reviewer.Status))
		if reviewer.Reason != "" && reviewer.Reason != review.CaptureError {
			lines = append(lines, reviewer.Reason)
		}
	}

	for _, line := range review.CoverageLines() {
		lines = append(lines, oneLine(line))
	}
	if len(review.Reviewers) == 0 && review.Reason != "" {
		lines = append(lines, review.Reason)
	}

	if review.NotVerified != "" {
		lines = append(lines, review.NotVerified)
	}

	if verification := review.Verification; verification != nil {
		status := "Finding verification · " + verification.Status
		if verification.RequestID != "" {
			status += " · " + verification.RequestID
		}

		lines = append(lines, status)
		if verification.Reason != "" {
			lines = append(lines, verification.Reason)
		}
	}

	var refuted []core.ReviewFinding
	for _, finding := range review.Findings {
		if finding.Verification == "refuted" {
			refuted = append(refuted, finding)
		} else {
			lines = appendFindingLines(lines, review, finding)
		}
	}

	if len(refuted) > 0 {
		expanded := m.expandedRefuted[m.data.Workers[m.selected].ID]
		glyph := "▸"
		if expanded {
			glyph = "▾"
		}

		lines = append(lines, fmt.Sprintf("%s Refuted (%d) · %s", glyph, len(refuted), m.keys.ctrl("G")))
		if expanded {
			for _, finding := range refuted {
				lines = appendFindingLines(lines, review, finding)
			}
		}
	}

	return lines
}

func appendFindingLines(lines []string, review *core.Review, finding core.ReviewFinding) []string {
	location := finding.File
	if location == "" && len(review.Reviewers) > 0 {
		location = "Location unavailable ·"
	} else if finding.Line > 0 {
		location += fmt.Sprintf(":%d", finding.Line)
	}

	reviewer := ""
	index := slices.IndexFunc(review.Reviewers, func(member core.ReviewerResult) bool {
		return member.RequestID == finding.ReviewerRequestID
	})
	if index >= 0 {
		reviewer = fmt.Sprintf("Reviewer %d · ", index+1)
	} else if finding.ReviewerRequestID != "" {
		reviewer = "Reviewer " + finding.ReviewerRequestID + " · "
	} else if len(review.Reviewers) == 1 {
		reviewer = "Reviewer 1 · "
	}

	state := ""
	switch finding.Verification {
	case "confirmed":
		state = "✓ confirmed · "
	case "refuted":
		state = "✕ refuted · "
	}
	dismissal, dismissed := review.Dismissal(finding.ID)
	if dismissed {
		state = "⊘ dismissed · " + state
	}

	lines = append(lines, state+reviewer+strings.TrimSpace(location+" "+finding.Message))
	if finding.VerificationReason != "" {
		lines = append(lines, finding.VerificationReason)
	}
	if dismissed {
		lines = append(lines, "Dismissed by "+dismissal.Dismisser()+": "+dismissal.Reason)
	}

	return lines
}

func (m *model) toggleRefutedFindings() bool {
	if !m.hasSelectedWorker() || m.detailOpen() {
		return false
	}

	worker := m.data.Workers[m.selected]
	if !m.paneHasRefutedFindings(worker) {
		return false
	}

	workerID := worker.ID
	if m.expandedRefuted == nil {
		m.expandedRefuted = make(map[string]bool)
	}
	if m.expandedRefuted[workerID] {
		delete(m.expandedRefuted, workerID)
	} else {
		m.expandedRefuted[workerID] = true
	}

	return true
}

func hasRefutedFindings(review *core.Review) bool {
	return review != nil && slices.ContainsFunc(review.Findings, func(f core.ReviewFinding) bool {
		return f.Verification == "refuted"
	})
}

func (m model) paneHasRefutedFindings(worker core.Worker) bool {
	if m.changes == nil {
		return slices.ContainsFunc(worker.RequestIDs, func(id string) bool {
			return slices.ContainsFunc(m.conversationReviewPanels(m.data.Requests[id]), hasRefutedFindings)
		})
	}

	reviewed := core.LatestReviewedRequest(worker.RequestIDs, func(id string) core.Request { return m.data.Requests[id] })
	if hasRefutedFindings(reviewed.Review) {
		return true
	}

	if len(worker.RequestIDs) > 0 {
		latest := m.data.Requests[worker.RequestIDs[len(worker.RequestIDs)-1]]
		if loop := m.correctionLoopFor(latest); loop != nil {
			return slices.ContainsFunc(loop.Rounds, func(round core.CorrectionRound) bool {
				return hasRefutedFindings(correctionRoundPanel(m.data.Requests[round.WriterRequestID], round))
			})
		}
	}
	return false
}

func correctionLines(loop *core.CorrectionLoop, panelLines func(core.CorrectionRound) []string) []string {
	lines := []string{fmt.Sprintf("Correction round %d of %d", loop.Round, loop.Limit)}
	for i, round := range loop.Rounds {
		link := fmt.Sprintf("Round %d · Writer %s", i, round.WriterRequestID)
		if round.ReviewerRequestID != "" {
			link += " · Reviewer " + round.ReviewerRequestID
		}

		lines = append(lines, link)
		if round.TestReport != "" {
			evidence := "No observed test"
			if round.Test != nil {
				evidence = round.Test.Command + " · " + round.Test.Result
			}
			lines = append(lines, "Test evidence · "+evidence, "Writer report · "+round.TestReport)
		}

		if panelLines != nil {
			lines = append(lines, panelLines(round)...)
		}
	}

	if loop.StopReason != "" {
		lines = append(lines, "Loop stopped · "+loop.StopReason)
	}
	if loop.StopReason == "" && !loop.StartsAt.IsZero() {
		lines = append(lines, loop.HoldNotice()+" Alt+D dismisses.")
	}

	return lines
}

func (m model) correctionLoopFor(request core.Request) *core.CorrectionLoop {
	if request.CorrectionRootID != "" {
		return m.data.Requests[request.CorrectionRootID].Correction
	}

	return request.Correction
}

func (m model) conversationReviewPanels(request core.Request) []*core.Review {
	review := request.Review
	if review == nil || (review.WriterRequestID != request.RequestID && strings.HasPrefix(request.Reply, review.Report())) {
		return nil
	}

	if loop := m.correctionLoopFor(request); len(request.ReviewHistory) > 0 && loop != nil {
		for _, round := range loop.Rounds {
			if round.WriterRequestID == request.RequestID && round.ReviewerRequestID != review.ReviewerRequestID {
				if prior := correctionRoundPanel(request, round); prior != nil {
					return []*core.Review{prior, review}
				}
			}
		}
	}

	return []*core.Review{review}
}

func correctionRoundPanel(request core.Request, round core.CorrectionRound) *core.Review {
	if round.ReviewerRequestID == "" {
		return nil
	}

	if review := request.Review; review != nil && review.ReviewerRequestID == round.ReviewerRequestID {
		return review
	}

	for _, review := range slices.Backward(request.ReviewHistory) {
		if review.ReviewerRequestID == round.ReviewerRequestID {
			return &review
		}
	}

	return nil
}
