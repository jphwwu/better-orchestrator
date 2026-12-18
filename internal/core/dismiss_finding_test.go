package core

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func dismissalPanel(t *testing.T, verify bool) *correctionFixture {
	t.Helper()
	options := ReviewerOptions{Reviewers: []ReviewerSpec{{Runtime: RuntimeOpenCode, Model: "test/reviewer"}, {Runtime: RuntimeCodex}}, CorrectionRounds: 1}
	if verify {
		options.VerifyFindings = profilePointer(true)
	}
	f := startCorrectionWithOptions(t, options)
	f.turn(f.writer)
	return f
}

func (f *correctionFixture) requireNoWriterTurn() {
	f.Helper()
	select {
	case turn := <-f.writer.started:
		f.Fatalf("writer received a correction: %s", turn.Task)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestDismissedFindingIsLeftOutOfTheCorrection(t *testing.T) {
	t.Parallel()
	f := dismissalPanel(t, false)
	f.reviewer.reply <- mixedFindings
	first := f.wait(f.original.Review.ReviewerRequestID)
	if first.Correction.Round != 0 || len(first.Review.Findings) != 2 {
		t.Fatalf("unexpected pending panel: %+v", first.Review)
	}
	newline := first.Review.Findings[1].ID
	input := DismissFindingInput{RequestID: f.original.RequestID, FindingID: newline, Reason: "A follow-up asked for the newline."}

	if _, err := f.DismissOwnedFinding(input, WorkerOwner{OwnerID: "other", OwnerLabel: "Other"}); !errors.Is(err, ErrFindingDismissRefused) || !strings.Contains(err.Error(), "another conversation") {
		t.Fatalf("foreign conversation dismissed a finding: %v", err)
	}
	if _, err := f.DismissOwnedFinding(input, WorkerOwner{}); !errors.Is(err, ErrFindingDismissRefused) {
		t.Fatalf("caller without a conversation dismissed a finding: %v", err)
	}
	if _, err := f.DismissOwnedFinding(DismissFindingInput{RequestID: f.original.RequestID, FindingID: newline}, f.input.WorkerOwner); err == nil {
		t.Fatal("dismissed a finding without a reason")
	}
	if _, err := f.DismissOwnedFinding(DismissFindingInput{RequestID: f.original.RequestID, FindingID: "unknown", Reason: "No."}, f.input.WorkerOwner); !errors.Is(err, ErrFindingNotFound) {
		t.Fatalf("dismissed an unknown finding: %v", err)
	}

	// The reviewer's own request ID addresses the same panel.
	input.RequestID = first.RequestID
	dismissal, err := f.DismissOwnedFinding(input, f.input.WorkerOwner)
	if err != nil {
		t.Fatal(err)
	}
	if dismissal.Dismisser() != "conversation Correction project" || dismissal.Reason != input.Reason {
		t.Fatalf("dismissal = %+v", dismissal)
	}
	if _, err := f.DismissFinding(input); !errors.Is(err, ErrFindingDismissRefused) || !strings.Contains(err.Error(), "already dismissed") {
		t.Fatalf("dismissed a finding twice: %v", err)
	}

	f.writer.reply <- `{"verdict":"clean"}`
	verdict := f.wait(f.original.Review.Reviewers[1].RequestID)
	fix := f.turn(f.writer)
	if !strings.Contains(fix.Task, "Return 42.") || strings.Contains(fix.Task, "newline") {
		t.Fatalf("correction kept the dismissed finding: %s", fix.Task)
	}

	input.FindingID = first.Review.Findings[0].ID
	if _, err := f.DismissFinding(input); !errors.Is(err, ErrFindingDismissRefused) || !strings.Contains(err.Error(), "correction round for this review already started") {
		t.Fatalf("dismissed a finding after its correction started: %v", err)
	}

	status, err := f.Status(f.original.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := status.Review.Dismissal(newline); !ok || got.DismissedBy != findingDismissedByCoordinator || got.ConversationLabel != "Correction project" {
		t.Fatalf("status lost the dismissal: %+v", status.Review.Dismissals)
	}
	if !strings.Contains(verdict.Reply, "dismissed by conversation Correction project · A follow-up asked for the newline.") {
		t.Fatalf("review report hides the dismissal: %s", verdict.Reply)
	}
}

func TestRoundWithAllFindingsDismissedEndsWithoutCorrection(t *testing.T) {
	t.Parallel()
	f := dismissalPanel(t, true)
	f.reviewer.reply <- actionableVerdict
	f.wait(f.original.Review.ReviewerRequestID)
	f.writer.reply <- `{"verdict":"clean"}`
	panel := f.wait(f.original.Review.Reviewers[1].RequestID)
	f.turn(f.reviewer)
	if panel.Review.Verification == nil || panel.Review.Verification.RequestID == "" {
		t.Fatalf("verification did not start: %+v", panel.Review)
	}

	finding := panel.Review.Findings[0].ID
	if _, err := f.DismissFinding(DismissFindingInput{RequestID: panel.Review.Verification.RequestID, FindingID: finding, Reason: "The tab became a folded section."}); err != nil {
		t.Fatal(err)
	}
	f.reviewer.reply <- singleDecision(finding, "confirmed")
	final := f.wait(panel.Review.Verification.RequestID)
	f.requireNoWriterTurn()
	if final.Correction.StopReason != correctionDismissed || final.Correction.Round != 0 {
		t.Fatalf("correction = %+v", final.Correction)
	}
	if got, ok := final.Review.Dismissal(finding); !ok || got.Dismisser() != "the user in the TUI" || final.Review.Findings[0].Verification != "confirmed" {
		t.Fatalf("verification dropped the dismissal: %+v", final.Review)
	}

	restored := restartService(t, copyReviewRecords(t, f.stateDir))
	after, err := restored.Status(f.original.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := after.Review.Dismissal(finding); !ok {
		t.Fatalf("restart lost the dismissal: %+v", after.Review)
	}
}

func TestAllFindingsDismissedSkipVerification(t *testing.T) {
	t.Parallel()
	f := dismissalPanel(t, true)
	f.reviewer.reply <- actionableVerdict
	first := f.wait(f.original.Review.ReviewerRequestID)
	if _, err := f.DismissFinding(DismissFindingInput{RequestID: first.RequestID, FindingID: first.Review.Findings[0].ID, Reason: "Obsolete."}); err != nil {
		t.Fatal(err)
	}
	f.writer.reply <- `{"verdict":"clean"}`
	f.wait(f.original.Review.Reviewers[1].RequestID)
	select {
	case turn := <-f.reviewer.started:
		t.Fatalf("verifier started for dismissed findings: %s", turn.Task)
	case <-time.After(200 * time.Millisecond):
	}
	f.requireNoWriterTurn()
	status, err := f.Status(f.original.RequestID)
	if err != nil || status.Correction.StopReason != correctionDismissed || status.Review.Verification != nil {
		t.Fatalf("status = %+v, %+v, %v", status.Correction, status.Review.Verification, err)
	}
}
