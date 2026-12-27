package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const actionableVerdict = withCoverage + `{"verdict":"findings","findings":[{"file":"answer","line":1,"message":"Return 42."}]}`

// Script only the model turns. Requests, revision capture, reviewer snapshots,
// ownership, result delivery and recovery use the production service.
type correctionFixture struct {
	*testing.T
	*Service
	stop             context.CancelFunc
	writer, reviewer scriptedReviewRuntime
	input            StartInput
	original         Request
	receipt          Receipt
	review           worker.Request
	checkout         string
}

func startCorrectionFixture(t *testing.T, limit RoundLimit) *correctionFixture {
	t.Helper()
	return startCorrectionWithOptions(t, ReviewerOptions{Runtime: RuntimeOpenCode, Model: "test/reviewer", CorrectionRounds: limit})
}

func startCorrectionWithOptions(t *testing.T, options ReviewerOptions) *correctionFixture {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	s, err := NewService(ctx, t.TempDir(), "", "")
	if err != nil {
		stop()
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(); s.WaitForShutdown() })
	f := &correctionFixture{T: t, Service: s, stop: stop, writer: reviewRuntime(), reviewer: reviewRuntime()}
	s.backends.Register(worker.Codex, f.writer)
	s.backends.Register(worker.OpenCode, f.reviewer.withOpenCodeModelChecks())
	f.input = StartInput{Repository: initStartupTestRepository(t), Role: writing, Task: "Implement the answer", RunLabel: "Answer rollout",
		WorkerOwner: WorkerOwner{OwnerID: "owner", OwnerLabel: "Correction project"}, SubmissionID: "initial",
		Reviewer: options}
	receipt, err := s.Start(f.input)
	if err != nil {
		t.Fatal(err)
	}
	f.receipt = receipt
	f.checkout = f.turn(f.writer).Checkout
	f.edit("41")
	f.writer.reply <- "Initial implementation"
	f.original = f.wait(receipt.RequestID)
	f.review = f.turn(f.reviewer)
	return f
}

func (f *correctionFixture) turn(backend scriptedReviewRuntime) worker.Request {
	f.Helper()
	return waitScriptedTurn(f.T, backend)
}

func (f *correctionFixture) edit(value string) {
	f.Helper()
	if err := os.WriteFile(filepath.Join(f.checkout, "answer"), []byte(value), 0600); err != nil {
		f.Fatal(err)
	}
}

func (f *correctionFixture) wait(id string) Request {
	f.Helper()
	ctx, cancel := context.WithTimeout(f.Context(), 10*time.Second)
	defer cancel()
	req, err := f.Wait(ctx, id)
	if err != nil {
		f.Fatal(err)
	}
	return req
}

func (f *correctionFixture) fix() (worker.Request, string) {
	f.Helper()
	f.reviewer.reply <- actionableVerdict
	result := f.wait(f.original.Review.ReviewerRequestID)
	if result.Correction == nil || result.Correction.Round != 1 || result.Correction.StopReason != "" {
		f.Fatalf("expected one correction: %+v", result.Correction)
	}
	return f.turn(f.writer), result.Correction.Rounds[1].WriterRequestID
}

func TestCorrectionLoopDefaultsToManualFollowup(t *testing.T) {
	t.Parallel()
	f := startCorrectionFixture(t, 0)
	f.reviewer.reply <- actionableVerdict
	result := f.wait(f.original.Review.ReviewerRequestID)
	if result.Correction != nil || result.Review.Status != "findings" {
		t.Fatalf("manual review = %+v", result)
	}
	writer, err := f.Status(f.original.RequestID)
	if err != nil || writer.Correction != nil || writer.Review.Status != "findings" {
		t.Fatalf("writer = %+v, %v", writer, err)
	}
	if got := len(f.List().Workers[0].RequestIDs); got != 1 {
		t.Fatalf("manual review submitted %d writer requests", got)
	}
}

func TestCorrectionLoopLocalEndToEnd(t *testing.T) {
	t.Parallel()
	f := startCorrectionFixture(t, 1)
	requireSnapshotOwner(t, f.Service, f.original.Review.ReviewerWorkerID, f.input.WorkerOwner.OwnerID, f.input.WorkerOwner.OwnerLabel)
	if status, err := f.Status(f.original.Review.ReviewerRequestID); err != nil || status.RunLabel != f.input.RunLabel {
		t.Fatalf("initial reviewer run label = %q, %v", status.RunLabel, err)
	}

	fix, fixID := f.fix()
	if fix.Checkout != f.checkout || fix.Descriptor.AskApprovals || !strings.Contains(fix.Task, "Return 42.") || !strings.Contains(fix.Task, "Rerun relevant tests") {
		t.Fatalf("unexpected correction %s in %s", fix.Task, fix.Checkout)
	}
	if !strings.Contains(fix.Task, "its own commit") || !strings.Contains(fix.Task, "fixes review findings") || !strings.Contains(fix.Task, "commit message convention") {
		t.Fatalf("the correction does not ask for a commit message of its own: %s", fix.Task)
	}

	// Duplicate notification while the fix is in flight must not queue work.
	f.mu.Lock()
	first := f.requests[f.original.Review.ReviewerRequestID].request
	f.advanceCorrectionLocked(first, first.Review.Revision)
	f.mu.Unlock()
	if replay, err := f.Start(f.input); err != nil || !reflect.DeepEqual(replay, f.receipt) {
		t.Fatalf("submission replay = %+v, %v", replay, err)
	}

	f.edit("42")
	exit := 0
	test := runtime.ToolUpdate{TurnID: "fix", ItemID: "unit", Kind: "exec", Call: "go test ./answer", Status: toolRunning}
	fix.ObserveTool(test)
	test.Status, test.ExitCode = completed, &exit
	fix.ObserveTool(test)
	f.writer.reply <- "Corrected the answer.\nTest limitations: skipped device tests (no simulator)."
	corrected := f.wait(fixID)
	read := f.turn(f.reviewer)
	requireSnapshotOwner(t, f.Service, corrected.Review.ReviewerWorkerID, f.input.WorkerOwner.OwnerID, f.input.WorkerOwner.OwnerLabel)
	for _, id := range []string{fixID, corrected.Review.ReviewerRequestID} {
		if status, err := f.Status(id); err != nil || status.RunLabel != f.input.RunLabel {
			t.Fatalf("correction chain request %s run label = %q, %v", id, status.RunLabel, err)
		}
	}

	if read.Checkout == f.review.Checkout || read.Checkout == f.checkout || read.Descriptor.Role != worker.ReadOnly || read.Descriptor.AskApprovals || read.Descriptor.Model != "test/reviewer" || !strings.Contains(read.Task, f.input.Task) {
		t.Fatalf("expected a fresh reviewer for the original task: %+v", read.Descriptor)
	}

	var snapshot reviewSnapshot
	data, err := os.ReadFile(filepath.Join(read.Checkout, "changes.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &snapshot); err != nil || len(snapshot.Untracked) != 1 {
		t.Fatalf("snapshot: %s (%v)", data, err)
	}
	content, err := os.ReadFile(filepath.Join(read.Checkout, snapshot.Untracked[0].SnapshotFile))
	if err != nil || string(content) != "42" {
		t.Fatalf("reviewed answer = %q, %v", content, err)
	}
	f.reviewer.reply <- coveredClean
	verdict := f.wait(corrected.Review.ReviewerRequestID)
	if !strings.Contains(verdict.Reply, "skipped device tests") || !strings.Contains(verdict.Reply, "go test ./answer") {
		t.Fatalf("reply-only result omits tests: %q", verdict.Reply)
	}
	loop := verdict.Correction
	if loop == nil || loop.Round != 1 || loop.Limit != 1 || loop.StopReason != "clean" || len(loop.Rounds) != 2 || loop.Rounds[0].WriterRequestID != f.original.RequestID || loop.current().ReviewerRequestID != verdict.RequestID {
		t.Fatalf("final loop = %+v", loop)
	}
	evidence := loop.current()
	if evidence.Test == nil || evidence.Test.RequestID != fixID || evidence.Test.Result != "passed" || !strings.Contains(evidence.TestReport, "no simulator") {
		t.Fatalf("test evidence on final reviewer receipt = %+v", evidence)
	}

	current := inspectChanges(t, f.Service, fixID, false)
	if current.Review.Status != "clean" || current.ReviewMatch != "verified" || current.Test.Match != "verified" {
		t.Fatalf("fresh evidence = %+v", current)
	}
	original := inspectChanges(t, f.Service, f.original.RequestID, false)
	if original.Review.ReviewerRequestID != f.original.Review.ReviewerRequestID || original.Review.Status != "findings" {
		t.Fatalf("later correction replaced historical review: %+v", original.Review)
	}
	f.edit("43")
	later := inspectChanges(t, f.Service, fixID, false)
	if later.ReviewMatch != "stale" || later.Test.Match != "stale" || later.Correction.current().Test.Match != "stale" {
		t.Fatalf("later edit retained a verdict: %+v", later)
	}
	bundle, err := f.WaitAnyBundle(t.Context(), "owner", "", 0)
	if deliveries := bundle.Statuses; err != nil || len(deliveries) != 4 {
		t.Fatalf("linked deliveries = %+v, %v", deliveries, err)
	}
}

func TestCorrectionLoopStopsAfterFix(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"round limit reached", "unchanged code", failed} {
		t.Run(reason, func(t *testing.T) {
			f := startCorrectionFixture(t, 1)
			_, fixID := f.fix()
			switch reason {
			case "round limit reached":
				f.edit("still wrong")
				f.writer.reply <- "Tried a fix"
				req := f.wait(fixID)
				f.turn(f.reviewer)
				f.reviewer.reply <- actionableVerdict
				result := f.wait(req.Review.ReviewerRequestID)
				if result.Review.Status != "findings" {
					t.Fatal(result.Review)
				}
			case "unchanged code":
				f.writer.reply <- "No change"
			case failed:
				f.writer.failure <- errors.New("writer unavailable")
			}
			f.wait(fixID)
			status, err := f.Status(f.original.RequestID)
			if err != nil || status.Correction.StopReason != reason || status.Correction.Round != 1 || status.Review.Status != "findings" {
				t.Fatalf("stop = %+v %v", status.Correction, err)
			}
		})
	}
}

func TestCorrectionLoopCountsTwoRoundsAndKeepsBothReports(t *testing.T) {
	t.Parallel()
	f := startCorrectionFixture(t, 2)
	_, firstID := f.fix()
	f.edit("first correction")
	f.writer.reply <- "Test limitations: network suite blocked"
	first := f.wait(firstID)
	f.turn(f.reviewer)
	f.reviewer.reply <- actionableVerdict

	again := f.wait(first.Review.ReviewerRequestID)
	if again.Correction.Round != 2 || again.Correction.Limit != 2 {
		t.Fatal(again.Correction)
	}
	f.turn(f.writer)
	f.edit("second correction")
	f.writer.reply <- "Test limitations: device tests skipped"
	second := f.wait(again.Correction.current().WriterRequestID)
	f.turn(f.reviewer)
	f.reviewer.reply <- actionableVerdict

	result := f.wait(second.Review.ReviewerRequestID)
	rounds := result.Correction.Rounds
	if result.Correction.StopReason != "round limit reached" || len(rounds) != 3 || !strings.Contains(rounds[1].TestReport, "network suite") || !strings.Contains(rounds[2].TestReport, "device tests") {
		t.Fatal(result.Correction)
	}
}

func TestCorrectionLoopCommitOfIdenticalCodeDoesNotStartReview(t *testing.T) {
	t.Parallel()
	f := startCorrectionFixture(t, 1)
	_, fixID := f.fix()
	for _, args := range [][]string{{"add", "answer"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "Record existing source"}} {
		if _, err := gitOutput(t.Context(), f.checkout, args...); err != nil {
			t.Fatal(err)
		}
	}
	f.writer.reply <- "Committed the existing file."
	fix := f.wait(fixID)
	if fix.Correction.StopReason != "unchanged code" || fix.Review != nil || fix.FinishedRevision.Head == fix.Revision.Head {
		t.Fatalf("commit-only fix = %+v", fix)
	}
}

func TestCorrectionLoopAcceptsCommitOfReviewedFilesBeforeDispatch(t *testing.T) {
	t.Parallel()
	f := startCorrectionFixture(t, 1)
	for _, args := range [][]string{{"add", "answer"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "Commit reviewed answer"}} {
		if _, err := gitOutput(t.Context(), f.checkout, args...); err != nil {
			t.Fatal(err)
		}
	}

	_, fixID := f.fix()
	f.writer.reply <- "No further changes"
	fix := f.wait(fixID)
	if fix.Revision.Head == f.original.Review.Revision.Head || fix.Correction.StopReason != "unchanged code" {
		t.Fatalf("correction after committing the reviewed answer: %+v", fix)
	}
}

func TestCorrectionLoopReviewsRemovalOfAllChanges(t *testing.T) {
	t.Parallel()
	f := startCorrectionFixture(t, 1)
	_, fixID := f.fix()
	if err := os.Remove(filepath.Join(f.checkout, "answer")); err != nil {
		t.Fatal(err)
	}
	f.writer.reply <- "Removed the unintended change."
	fix := f.wait(fixID)
	if fix.Review == nil || fix.FinishedRevision.Changes != "" {
		t.Fatalf("reverted fix = %+v", fix)
	}
	f.turn(f.reviewer)
	f.reviewer.reply <- actionableVerdict
	if got := f.wait(fix.Review.ReviewerRequestID).Correction.StopReason; got != "round limit reached" {
		t.Fatal(got)
	}
}

func TestCorrectionLoopStopsDuringReview(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{canceled, "intervening request", "ownership changed", "stale or unverified review", "incomplete review"} {
		t.Run(reason, func(t *testing.T) {
			f := startCorrectionFixture(t, 1)
			switch reason {
			case canceled:
				stopped, err := f.Cancel(f.original.WorkerID, CancelOptions{})
				if err != nil || len(stopped.RequestIDs) != 0 || f.review.Cancel.Err() != nil {
					t.Fatalf("cancel idle writer = %+v, %v", stopped, err)
				}
				f.reviewer.reply <- actionableVerdict
			case "intervening request", "ownership changed":
				owner := "owner"
				if reason == "ownership changed" {
					owner = "other"
				}
				other, err := f.Submit(SubmitInput{WorkerID: f.original.WorkerID, WorkerOwner: WorkerOwner{OwnerID: owner, OwnerLabel: "Updated project label"}, Task: "Manual task"}, Coordinator)
				if err != nil {
					t.Fatal(err)
				}
				f.turn(f.writer)
				f.writer.reply <- "Finished manual task"
				f.wait(other.RequestID)
				f.reviewer.reply <- actionableVerdict
			case "stale or unverified review":
				f.edit("changed during review")
				f.reviewer.reply <- actionableVerdict
			case "incomplete review":
				f.reviewer.reply <- `{"verdict":"incomplete","reason":"Missing details","findings":[{"message":"Do not forward"}]}`
			}
			verdict := f.wait(f.original.Review.ReviewerRequestID)
			if reason == canceled && (verdict.Status != completed || verdict.Review.Status != "findings") {
				t.Fatalf("independent reviewer lost its findings: %+v", verdict)
			}
			if verdict.Correction.StopReason != reason || verdict.Correction.Round != 0 {
				t.Fatalf("loop after event = %+v", verdict.Correction)
			}
			if _, err := os.Stat(f.checkout); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCorrectionRequiresAssignedBranchAtReviewCompletionAndDispatch(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"review completion", "writer dispatch"} {
		for _, branch := range []string{"another branch", "detached HEAD"} {
			t.Run(stage+"/"+branch, func(t *testing.T) {
				f := startCorrectionFixture(t, 1)
				review := f.original.Review
				args := []string{"switch", "-c", "another-branch"}
				if branch == "detached HEAD" {
					args = []string{"switch", "--detach"}
				}
				if _, err := gitOutput(t.Context(), f.checkout, args...); err != nil {
					t.Fatal(err)
				}
				if checkoutRevision(t.Context(), f.checkout) != review.Revision {
					t.Fatal("fixture changed the reviewed commit or contents")
				}

				if stage == "review completion" {
					f.reviewer.reply <- actionableVerdict
					result := f.wait(review.ReviewerRequestID)
					if result.Correction.Round != 0 || result.Correction.StopReason != "stale or unverified review" {
						t.Fatalf("review scheduled a fix on %s: %+v", branch, result.Correction)
					}
					return
				}

				// Reproduce a switch just after the reviewer captured a valid revision.
				f.mu.Lock()
				run, err := f.workerLocked(review.ReviewerWorkerID)
				if err != nil {
					f.mu.Unlock()
					t.Fatal(err)
				}
				f.completeLocked(run, run.active, fixtureReview(run.worker.Repository, actionableVerdict), nil, finishEvidence{reviewCheckout: review.Revision})
				f.mu.Unlock()
				result := f.wait(review.ReviewerRequestID)
				if result.Correction.Round != 1 {
					t.Fatal("fixture did not admit a correction")
				}
				fix := f.wait(result.Correction.current().WriterRequestID)
				if fix.Status != failed || fix.Correction.StopReason != "stale or unverified review" || len(f.writer.started) != 0 {
					t.Fatalf("writer dispatched on %s: %+v", branch, fix)
				}
			})
		}
	}
}

func TestCancelingReviewerStopsItsReviewAndFutureCorrections(t *testing.T) {
	t.Parallel()
	f := startCorrectionFixture(t, 1)
	review := f.original.Review
	stopped, err := f.Cancel(review.ReviewerWorkerID, CancelOptions{})
	if err != nil || len(stopped.RequestIDs) != 1 || stopped.RequestIDs[0] != review.ReviewerRequestID {
		t.Fatalf("cancel reviewer = %+v, %v", stopped, err)
	}

	result := f.wait(review.ReviewerRequestID)
	if result.Status != canceled || result.Review.Status != "incomplete" || result.Correction.StopReason != canceled || result.Correction.Round != 0 {
		t.Fatalf("canceled review = %+v", result)
	}
}

func TestExplicitCorrectionReviewRequiresCurrentWritingRequestAndOwner(t *testing.T) {
	t.Parallel()
	f := startCorrectionFixture(t, 1)
	f.reviewer.reply <- coveredClean
	f.wait(f.original.Review.ReviewerRequestID)
	latest, err := f.Submit(SubmitInput{WorkerID: f.original.WorkerID, Task: "Manual follow-up"}, User)
	if err != nil {
		t.Fatal(err)
	}
	f.turn(f.writer)
	f.writer.reply <- "Inspected work"
	f.wait(latest.RequestID)

	review := ReviewRequestInput{RequestID: latest.RequestID, Reviewer: f.input.Reviewer, WorkerOwner: WorkerOwner{OwnerID: "other"}}
	if _, err = f.StartIndependentReview(t.Context(), review); err == nil {
		t.Fatal("another owner enabled corrections")
	}
	review.WorkerOwner.OwnerID = "owner"
	review.RequestID = f.original.RequestID
	if _, err = f.StartIndependentReview(t.Context(), review); err == nil {
		t.Fatal("enabled corrections across an intervening task")
	}
	review.RequestID = latest.RequestID
	// The follow-up would hold the correction for dismissals; this test is about eligibility.
	f.mu.Lock()
	f.correctionHold = 0
	f.mu.Unlock()
	receipt, err := f.StartIndependentReview(t.Context(), review)
	if err != nil {
		t.Fatal(err)
	}
	f.turn(f.reviewer)
	f.reviewer.reply <- actionableVerdict
	first := f.wait(receipt.RequestID)
	if first.Correction.Round != 1 || first.Correction.Rounds[0].WriterRequestID != latest.RequestID {
		t.Fatal(first.Correction)
	}
	f.turn(f.writer)
	f.writer.reply <- "No further change"
	if got := f.wait(first.Correction.current().WriterRequestID).Correction.StopReason; got != "unchanged code" {
		t.Fatal(got)
	}
}

func TestCorrectionLimitRequiresPositiveFiniteInteger(t *testing.T) {
	t.Parallel()
	s := capabilityService(t, nil)
	for _, raw := range []string{"0", "-1", "1.5", "null", `"forever"`, "99999999999999999999999"} {
		var options ReviewerOptions
		if err := json.Unmarshal([]byte(`{"runtime":"codex","correction_rounds":`+raw+"}"), &options); err == nil {
			t.Errorf("accepted correction limit %s", raw)
		}
	}
	for _, opts := range []ReviewerOptions{{CorrectionRounds: 1}, {Runtime: RuntimeCodex, CorrectionRounds: -1}} {
		if err := s.validateReviewers(opts, writing); err == nil {
			t.Errorf("invalid correction options %+v", opts)
		}
	}
}

func TestCorrectionLoopRecoveryStopsInFlightFix(t *testing.T) {
	t.Parallel()
	f := startCorrectionFixture(t, 1)
	_, fixID := f.fix()
	f.stop()
	f.WaitForShutdown()
	restored := newStartupTestService(t, f.stateDir, startupTestBackend{})
	status, err := restored.Status(f.original.RequestID)
	if err != nil || status.Correction.StopReason != interrupted || status.Correction.Round != 1 || status.Review.Status != "findings" {
		t.Fatalf("recovered loop = %+v %v", status.Correction, err)
	}
	fix, err := restored.Status(fixID)
	if err != nil || fix.Status != interrupted || fix.Worktree.Path != f.checkout {
		t.Fatalf("recovered fix = %+v, %v", fix, err)
	}
	replay, err := restored.Start(f.input)
	if err != nil || !reflect.DeepEqual(replay, f.receipt) || len(restored.requests) != 3 {
		t.Fatalf("restart replay = %+v with %d requests, %v", replay, len(restored.requests), err)
	}
}
