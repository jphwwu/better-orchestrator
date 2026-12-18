package core

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// heldClock replaces the hold's clock: now is fixed and a scheduled resume
// runs only when the test fires it.
type heldClock struct {
	now    time.Time
	delays chan time.Duration
	resume chan func()
}

func (c *heldClock) install(s *Service) {
	s.now = func() time.Time { return c.now }
	s.afterFunc = func(delay time.Duration, run func()) {
		c.delays <- delay
		c.resume <- run
	}
}

func (c *heldClock) delay(t *testing.T) time.Duration {
	t.Helper()
	select {
	case delay := <-c.delays:
		return delay
	case <-time.After(10 * time.Second):
		t.Fatal("no correction hold was scheduled")
	}
	return 0
}

func (c *heldClock) fire(t *testing.T) {
	t.Helper()
	select {
	case run := <-c.resume:
		run()
	case <-time.After(10 * time.Second):
		t.Fatal("no correction hold was scheduled")
	}
}

// startFollowUpCorrection reviews a follow-up, so the reviewed change carries
// a later instruction, and returns the reviewer's verdict with findings.
func startFollowUpCorrection(t *testing.T) (*correctionFixture, *heldClock, Request) {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	s, err := NewService(ctx, t.TempDir(), "", "")
	if err != nil {
		stop()
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(); s.WaitForShutdown() })
	clock := &heldClock{now: time.Date(2026, 12, 9, 22, 0, 0, 0, time.UTC), delays: make(chan time.Duration, 1), resume: make(chan func(), 1)}
	clock.install(s)
	f := &correctionFixture{T: t, Service: s, stop: stop, writer: reviewRuntime(), reviewer: reviewRuntime()}
	s.backends.Register(worker.Codex, f.writer)
	s.backends.Register(worker.OpenCode, f.reviewer.withOpenCodeModelChecks())
	owner := WorkerOwner{OwnerID: "owner", OwnerLabel: "Layout"}
	f.input = StartInput{Repository: initStartupTestRepository(t), Role: writing, Task: "Build a tab.", WorkerOwner: owner}
	first, err := s.Start(f.input)
	if err != nil {
		t.Fatal(err)
	}
	f.checkout = f.turn(f.writer).Checkout
	f.edit("41")
	f.writer.reply <- "Built the tab."
	f.wait(first.RequestID)

	followUp, err := s.Submit(SubmitInput{WorkerID: first.WorkerID, Task: "Use a folded section instead of the tab.", WorkerOwner: owner,
		Reviewer: ReviewerOptions{Runtime: RuntimeOpenCode, Model: "test/reviewer", CorrectionRounds: 1}}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	f.turn(f.writer)
	f.edit("42")
	f.writer.reply <- "Folded."
	f.original = f.wait(followUp.RequestID)
	f.turn(f.reviewer)
	f.reviewer.reply <- mixedFindings
	return f, clock, f.wait(f.original.Review.ReviewerRequestID)
}

func TestCorrectionWaitsForDismissalsWhenLaterInstructionsExist(t *testing.T) {
	t.Parallel()
	f, clock, verdict := startFollowUpCorrection(t)
	if delay := clock.delay(t); delay != DefaultCorrectionHold {
		t.Fatalf("hold = %v", delay)
	}
	want := clock.now.Add(DefaultCorrectionHold)
	if verdict.Correction == nil || !verdict.Correction.StartsAt.Equal(want) || verdict.Correction.Round != 0 {
		t.Fatalf("correction during the hold = %+v", verdict.Correction)
	}
	if !strings.Contains(verdict.Reply, "Correction starts at ") || !strings.Contains(verdict.Reply, "dismiss findings") {
		t.Fatalf("verdict does not announce the hold: %s", verdict.Reply)
	}
	f.requireNoWriterTurn()

	if _, err := f.DismissOwnedFinding(DismissFindingInput{RequestID: verdict.RequestID, FindingID: verdict.Review.Findings[1].ID, Reason: "Out of scope."}, f.input.WorkerOwner); err != nil {
		t.Fatal(err)
	}
	clock.fire(t)
	fix := f.turn(f.writer)
	for _, want := range []string{"Build a tab.", "overrides", "Use a folded section instead of the tab.", "Return 42."} {
		if !strings.Contains(fix.Task, want) {
			t.Errorf("correction task lacks %q: %s", want, fix.Task)
		}
	}
	if strings.Contains(fix.Task, "newline") {
		t.Errorf("correction kept the dismissed finding: %s", fix.Task)
	}
	status, err := f.Status(f.original.RequestID)
	if err != nil || status.Correction.Round != 1 || !status.Correction.StartsAt.IsZero() {
		t.Fatalf("correction after the hold = %+v, %v", status.Correction, err)
	}
	input := DismissFindingInput{RequestID: verdict.RequestID, FindingID: verdict.Review.Findings[0].ID, Reason: "Too late."}
	if _, err := f.DismissFinding(input); !errors.Is(err, ErrFindingDismissRefused) {
		t.Fatalf("dismissed after the correction started: %v", err)
	}
}

func TestCancelStopsAHeldCorrectionEvenWhenSavingTheStopFails(t *testing.T) {
	t.Parallel()
	state, run := admittedWorker(t)
	root := run.active
	if err := state.startRequest(run, run.worker, root); err != nil {
		t.Fatal(err)
	}
	end := run.ending(root, completed, nil)
	end.request.enableCorrection(ReviewerOptions{CorrectionRounds: 1})
	end.request.Correction.StartsAt = time.Now().Add(DefaultCorrectionHold)
	if err := state.endRequest(run, root, end); err != nil {
		t.Fatal(err)
	}
	s := Service{context: t.Context(), requestState: *state}
	defer blockStateWrites(&s.requestState)()
	if _, err := s.Cancel(run.worker.ID, CancelOptions{}); err == nil {
		t.Fatal("cancel did not report the failed save")
	}
	status, err := s.Status(root.request.RequestID)
	if err != nil || status.Correction.StopReason != canceled || !status.Correction.StartsAt.IsZero() {
		t.Fatalf("correction after cancel = %+v, %v", status.Correction, err)
	}
}

func TestHeldCorrectionEndsDismissedWhenNothingIsLeft(t *testing.T) {
	t.Parallel()
	f, clock, verdict := startFollowUpCorrection(t)
	clock.delay(t)
	for _, finding := range verdict.Review.Findings {
		if _, err := f.DismissFinding(DismissFindingInput{RequestID: f.original.RequestID, FindingID: finding.ID, Reason: "The tab is gone."}); err != nil {
			t.Fatal(err)
		}
	}
	clock.fire(t)
	f.requireNoWriterTurn()
	status, err := f.Status(f.original.RequestID)
	if err != nil || status.Correction.StopReason != correctionDismissed || !status.Correction.StartsAt.IsZero() {
		t.Fatalf("correction = %+v, %v", status.Correction, err)
	}
}

func TestRestartDuringCorrectionHoldRecordsInterrupted(t *testing.T) {
	t.Parallel()
	f, clock, _ := startFollowUpCorrection(t)
	clock.delay(t)
	restored := restartService(t, copyReviewRecords(t, f.stateDir))
	status, err := restored.Status(f.original.RequestID)
	if err != nil || status.Correction.StopReason != interrupted || !status.Correction.StartsAt.IsZero() {
		t.Fatalf("restored correction = %+v, %v", status.Correction, err)
	}
}

func TestListMarksWriterInHeldCorrectionAsInCorrectionLoop(t *testing.T) {
	t.Parallel()
	f, clock, _ := startFollowUpCorrection(t)
	clock.delay(t)

	var writer *Worker
	for _, listed := range f.List().Workers {
		if listed.ID == f.original.WorkerID {
			writer = &listed
		}
	}
	if writer == nil || writer.Status != ready || !writer.InCorrectionLoop {
		t.Fatalf("writer during the hold = %+v, want ready and in a correction loop", writer)
	}
}
