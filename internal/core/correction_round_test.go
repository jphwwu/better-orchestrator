package core

import (
	"errors"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// writerCondition changes the writer or its loop at the moment a failed check
// or a review verdict decides on the next correction round.
type writerCondition func(s *Service, writer *workerRun, root *requestRun)

func writerClosed(_ *Service, writer *workerRun, _ *requestRun) { writer.worker.Closed = true }

func worktreeRemoved(_ *Service, writer *workerRun, _ *requestRun) {
	writer.worker.WorktreeRemoved = true
}

func worktreeBeingRemoved(s *Service, writer *workerRun, _ *requestRun) {
	s.removing[writer.worker.Worktree.Path] = true
}

func writerOwnerChanged(_ *Service, writer *workerRun, _ *requestRun) {
	writer.worker.OwnerID = "other"
}

func noRoundLeft(_ *Service, _ *workerRun, root *requestRun) {
	root.request.Correction.Limit = RoundLimit(root.request.Correction.Round)
}

// applyLocked applies the conditions to the writer of the root request.
func applyLocked(t *testing.T, s *Service, workerID, rootID string, conditions []writerCondition) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	writer, err := s.workerLocked(workerID)
	if err != nil {
		t.Error(err)
		return
	}
	for _, condition := range conditions {
		condition(s, writer, s.requests[rootID])
	}
}

// stopAfterFailedCheck lets the first check fail while the conditions hold
// and returns the root's loop.
func stopAfterFailedCheck(t *testing.T, conditions []writerCondition) (*CorrectionLoop, *checkFixture) {
	t.Helper()
	script := &checkScript{answers: []sandbox.CommandRun{failedRun(1, "boom")}}
	var f *checkFixture
	script.effect = func(int, sandbox.HostCommand) {
		applyLocked(t, f.Service, f.receipt.WorkerID, f.receipt.RequestID, conditions)
	}
	f = startWithCheck(t, []string{"make build"}, reviewerWith(2), script)
	f.edit("41")
	f.writer.reply <- "Implemented."
	return f.wait(f.receipt.RequestID).Correction, f
}

// stopAfterReview lets the reviewer send findings while the conditions hold
// and returns the root's loop.
func stopAfterReview(t *testing.T, verdict string, conditions []writerCondition) (*CorrectionLoop, *correctionFixture) {
	t.Helper()
	f := startCorrectionFixture(t, 2)
	applyLocked(t, f.Service, f.original.WorkerID, f.original.RequestID, conditions)
	f.reviewer.reply <- verdict
	return f.wait(f.original.Review.ReviewerRequestID).Correction, f
}

// Both ways into the next round share the writer's stop reasons and their
// order; only the reason for a spent limit is named by the trigger.
func TestCheckAndReviewStopTheNextRoundForTheSameWriterReasons(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name                    string
		conditions              []writerCondition
		afterCheck, afterReview string
	}{
		{"writer closed", []writerCondition{writerClosed}, "writer unavailable", "writer unavailable"},
		{"worktree removed", []writerCondition{worktreeRemoved}, "writer unavailable", "writer unavailable"},
		{"worktree being removed", []writerCondition{worktreeBeingRemoved}, "writer unavailable", "writer unavailable"},
		{"ownership changed", []writerCondition{writerOwnerChanged}, "ownership changed", "ownership changed"},
		{"no round left", []writerCondition{noRoundLeft}, correctionCheckFailed, "round limit reached"},
		{"closed comes before owner and limit", []writerCondition{noRoundLeft, writerOwnerChanged, writerClosed}, "writer unavailable", "writer unavailable"},
		{"owner comes before limit", []writerCondition{noRoundLeft, writerOwnerChanged}, "ownership changed", "ownership changed"},
	}
	for _, c := range cases {
		t.Run(c.name+"/check", func(t *testing.T) {
			t.Parallel()
			loop, f := stopAfterFailedCheck(t, c.conditions)
			if loop == nil || loop.StopReason != c.afterCheck || loop.Round != 0 || len(loop.Rounds) != 1 {
				t.Fatalf("loop = %+v, want stopped with %q before a round", loop, c.afterCheck)
			}
			f.noTurn(f.writer)
			f.noTurn(f.reviewer)
		})
		t.Run(c.name+"/review", func(t *testing.T) {
			t.Parallel()
			loop, f := stopAfterReview(t, actionableVerdict, c.conditions)
			if loop == nil || loop.StopReason != c.afterReview || loop.Round != 0 || len(loop.Rounds) != 1 {
				t.Fatalf("loop = %+v, want stopped with %q before a round", loop, c.afterReview)
			}
			f.requireNoWriterTurn()
		})
	}
}

// What the outcome itself says comes before the writer's reasons: a check
// that could not run, a reviewer that failed. A review without a usable
// verdict comes after them.
func TestOutcomeStopsKeepTheirPlaceBeforeOrAfterTheWriter(t *testing.T) {
	t.Parallel()
	t.Run("check could not run", func(t *testing.T) {
		t.Parallel()
		script := &checkScript{errs: []error{errors.New("start the host sandbox: no such file")}}
		var f *checkFixture
		script.effect = func(int, sandbox.HostCommand) {
			applyLocked(t, f.Service, f.receipt.WorkerID, f.receipt.RequestID, []writerCondition{writerClosed})
		}
		f = startWithCheck(t, []string{"make build"}, reviewerWith(2), script)
		f.edit("41")
		f.writer.reply <- "Implemented."
		if loop := f.wait(f.receipt.RequestID).Correction; loop.StopReason != correctionCheckError || loop.Round != 0 {
			t.Fatalf("loop = %+v", loop)
		}
		f.noTurn(f.writer)
	})
	t.Run("reviewer failed", func(t *testing.T) {
		t.Parallel()
		f := startCorrectionFixture(t, 2)
		applyLocked(t, f.Service, f.original.WorkerID, f.original.RequestID, []writerCondition{writerClosed})
		f.reviewer.failure <- errors.New("reviewer crashed")
		if loop := f.wait(f.original.Review.ReviewerRequestID).Correction; loop.StopReason != failed || loop.Round != 0 {
			t.Fatalf("loop = %+v", loop)
		}
		f.requireNoWriterTurn()
	})
	t.Run("incomplete review", func(t *testing.T) {
		t.Parallel()
		loop, f := stopAfterReview(t, `{"verdict":"incomplete","reason":"Missing details"}`, []writerCondition{writerClosed})
		if loop.StopReason != "writer unavailable" || loop.Round != 0 {
			t.Fatalf("loop = %+v", loop)
		}
		f.requireNoWriterTurn()
	})
	t.Run("clean review at the limit", func(t *testing.T) {
		t.Parallel()
		loop, f := stopAfterReview(t, `{"verdict":"clean"}`, []writerCondition{noRoundLeft})
		if loop.StopReason != reviewClean || loop.Round != 0 {
			t.Fatalf("loop = %+v", loop)
		}
		f.requireNoWriterTurn()
	})
}

// A message for the writer while its check runs stops the loop as it does
// while its review runs, and the writer gets the message, not the failure.
func TestSubmitDuringAFailingCheckStopsTheLoopAsDuringAReview(t *testing.T) {
	t.Parallel()
	for owner, want := range map[string]string{"owner": "intervening request", "other": "ownership changed"} {
		t.Run(want, func(t *testing.T) {
			t.Parallel()
			script := &checkScript{answers: []sandbox.CommandRun{failedRun(1, "boom")}, block: make(chan struct{}), entered: make(chan struct{}, 1)}
			f := startWithCheck(t, []string{"make build"}, reviewerWith(2), script)
			f.edit("41")
			f.writer.reply <- "Implemented."
			<-script.entered

			manual, err := f.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, WorkerOwner: WorkerOwner{OwnerID: owner, OwnerLabel: "Check project"}, Task: "Manual task"}, Coordinator)
			if err != nil {
				t.Fatal(err)
			}
			close(script.block)
			root := f.wait(f.receipt.RequestID)
			if root.Check == nil || root.Check.Status != checkFailed {
				t.Fatalf("check = %+v", root.Check)
			}
			if root.Correction.StopReason != want || root.Correction.Round != 0 {
				t.Fatalf("loop = %+v", root.Correction)
			}
			if next := f.turn(f.writer); next.RequestID != manual.RequestID || strings.Contains(next.Task, "failed check") {
				t.Fatalf("the writer got %s instead of the message:\n%.200s", next.RequestID, next.Task)
			}
		})
	}
}

// The round for a failed check is checked against the writer's checkout once
// more right before its prompt: a checkout on another branch gets no prompt.
func TestFailedCheckRoundSendsNoPromptWhenTheCheckoutChangedBeforeIt(t *testing.T) {
	t.Parallel()
	script := &checkScript{answers: []sandbox.CommandRun{failedRun(1, "boom")}}
	var f *checkFixture
	script.effect = func(int, sandbox.HostCommand) {
		if _, err := gitOutput(t.Context(), f.checkout, "switch", "-c", "another-branch"); err != nil {
			t.Error(err)
		}
	}
	f = startWithCheck(t, []string{"make build"}, reviewerWith(2), script)
	f.edit("41")
	f.writer.reply <- "Implemented."
	original := f.wait(f.receipt.RequestID)
	if original.Correction.Round != 1 {
		t.Fatalf("the failed check reserved no round: %+v", original.Correction)
	}

	round := f.wait(original.Correction.Rounds[1].WriterRequestID)
	if round.Status != failed || round.Correction.StopReason != correctionCheckWorktree {
		t.Fatalf("round = %s, loop = %+v", round.Status, round.Correction)
	}
	f.noTurn(f.writer)
}

// A hold ends with every rule applied again: a writer that changed hands
// during the hold gets no round.
func TestHeldCorrectionRechecksTheWriterWhenTheHoldEnds(t *testing.T) {
	t.Parallel()
	f, clock, _ := startFollowUpCorrection(t)
	clock.delay(t)
	applyLocked(t, f.Service, f.original.WorkerID, f.original.RequestID, []writerCondition{writerOwnerChanged})
	clock.fire(t)
	f.requireNoWriterTurn()

	status, err := f.Status(f.original.RequestID)
	if err != nil || status.Correction.StopReason != "ownership changed" || status.Correction.Round != 0 || !status.Correction.StartsAt.IsZero() {
		t.Fatalf("correction = %+v, %v", status.Correction, err)
	}
}

// A round whose reservation cannot be saved is not sent, and a restart does
// not send it either.
func TestUnsavedRoundIsNotSentNorReplayedAfterARestart(t *testing.T) {
	t.Parallel()
	f, clock, _ := startFollowUpCorrection(t)
	clock.delay(t)
	f.mu.Lock()
	restore := blockStateWrites(&f.requestState)
	f.mu.Unlock()
	clock.fire(t)
	f.requireNoWriterTurn()

	status, err := f.Status(f.original.RequestID)
	if err != nil || !strings.HasPrefix(status.Correction.StopReason, "correction failed: ") || status.Correction.Round != 0 || len(status.Correction.Rounds) != 1 {
		t.Fatalf("correction = %+v, %v", status.Correction, err)
	}
	f.mu.Lock()
	restore()
	requests := len(f.requests)
	f.mu.Unlock()

	f.stop()
	f.WaitForShutdown()
	restored := newStartupTestService(t, f.stateDir, startupTestBackend{})
	status, err = restored.Status(f.original.RequestID)
	if err != nil || status.Correction.StopReason != interrupted || status.Correction.Round != 0 || len(status.Correction.Rounds) != 1 {
		t.Fatalf("restored correction = %+v, %v", status.Correction, err)
	}
	if len(restored.requests) != requests {
		t.Fatalf("restart recorded %d requests, want %d", len(restored.requests), requests)
	}
}

// A restart during a round for a failed check stops the loop and does not
// send the round again.
func TestRestartDuringAFailedCheckRoundDoesNotReplayIt(t *testing.T) {
	t.Parallel()
	script := &checkScript{answers: []sandbox.CommandRun{failedRun(1, "boom")}}
	f := startWithCheck(t, []string{"make build"}, reviewerWith(2), script)
	f.edit("41")
	f.writer.reply <- "Implemented."
	original := f.wait(f.receipt.RequestID)
	f.turn(f.writer)
	f.mu.Lock()
	requests := len(f.requests)
	f.mu.Unlock()

	f.stop()
	f.WaitForShutdown()
	restored := newStartupTestService(t, f.stateDir, startupTestBackend{})
	root, err := restored.Status(f.receipt.RequestID)
	if err != nil || root.Correction.StopReason != interrupted || root.Correction.Round != 1 {
		t.Fatalf("restored loop = %+v, %v", root.Correction, err)
	}
	round, err := restored.Status(original.Correction.Rounds[1].WriterRequestID)
	if err != nil || round.Status != interrupted {
		t.Fatalf("restored round = %+v, %v", round.Status, err)
	}
	if len(restored.requests) != requests {
		t.Fatalf("restart recorded %d requests, want %d", len(restored.requests), requests)
	}
}
