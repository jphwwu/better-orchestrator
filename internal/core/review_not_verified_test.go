package core

import (
	"strings"
	"testing"
)

const incompleteWithFinding = `{"verdict":"incomplete","reason":"Missing test fixture","findings":[{"message":"Return 42.","file":"answer","line":1}]}`

func TestIncompleteReviewWithFindingsSaysWhyNothingWasVerified(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		verify bool
		want   string
	}{
		{"verification on", true, "not verified: the review is incomplete (Missing test fixture)"},
		{"verification off", false, "not verified: verification is off"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := startCorrectionWithOptions(t, ReviewerOptions{Runtime: RuntimeOpenCode, VerifyFindings: profilePointer(tc.verify)})
			f.reviewer.reply <- incompleteWithFinding
			f.wait(f.original.Review.ReviewerRequestID)
			status, err := f.Status(f.original.RequestID)
			if err != nil {
				t.Fatal(err)
			}
			review := status.Review
			if review.Status != "incomplete" || len(review.Findings) != 1 || review.Verification != nil || review.NotVerified != tc.want {
				t.Fatalf("review = %+v", review)
			}
			if report := review.Report(); !strings.Contains(report, tc.want) || !strings.Contains(report, "Return 42.") {
				t.Errorf("report lacks the note or the finding:\n%s", report)
			}
			wantOutcome := "incomplete with findings: not verified, not corrected (Missing test fixture)"
			if got := status.CoordinatorResult(false).ReviewOutcome; got != wantOutcome {
				t.Errorf("review_outcome = %q, want %q", got, wantOutcome)
			}
		})
	}
}

func TestPanelWithFindingsAndAnIncompleteReviewerStillVerifies(t *testing.T) {
	t.Parallel()
	f := startCorrectionWithOptions(t, ReviewerOptions{
		Reviewers:      []ReviewerSpec{{Runtime: RuntimeOpenCode}, {Runtime: RuntimeCodex}},
		VerifyFindings: profilePointer(true),
	})
	f.turn(f.writer)
	f.reviewer.reply <- actionableVerdict
	f.wait(f.original.Review.ReviewerRequestID)
	f.writer.reply <- `{"verdict":"incomplete","reason":"Missing test fixture."}`
	panel := f.wait(f.original.Review.Reviewers[1].RequestID)
	if panel.Review.Verification == nil || panel.Review.NotVerified != "" {
		t.Fatalf("panel = %+v", panel.Review)
	}
	f.turn(f.reviewer)
	f.reviewer.reply <- singleDecision(panel.Review.Findings[0].ID, "confirmed")
	panel = f.wait(panel.Review.Verification.RequestID)
	if panel.Review.Status != "findings" || panel.Review.Verification.Status != "completed" || panel.Review.Findings[0].Verification != "confirmed" {
		t.Fatalf("panel after verification = %+v", panel.Review)
	}
	if report := panel.Review.Report(); !strings.Contains(report, "Reviewer "+panel.Review.Reviewers[1].RequestID) || !strings.Contains(report, "Missing test fixture.") {
		t.Errorf("report does not name the incomplete reviewer and its reason:\n%s", report)
	}
}

func TestIncompleteReviewWithFindingsInALaterRoundIsTheOutcomeOfTheRoot(t *testing.T) {
	t.Parallel()
	f := startCorrectionFixture(t, 2)
	_, firstID := f.fix()
	f.edit("first correction")
	f.writer.reply <- "Test limitations: none"
	first := f.wait(firstID)
	f.turn(f.reviewer)
	f.reviewer.reply <- incompleteWithFinding

	result := f.wait(first.Review.ReviewerRequestID)
	if loop := result.Correction; loop.Round != 1 || loop.StopReason != "incomplete review" {
		t.Fatalf("loop = %+v", loop)
	}

	status, err := f.Status(f.original.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	wantOutcome := "incomplete with findings: not verified, not corrected (Missing test fixture)"
	if got := status.CoordinatorResult(false).ReviewOutcome; got != wantOutcome {
		t.Errorf("review_outcome = %q, want %q", got, wantOutcome)
	}
}
