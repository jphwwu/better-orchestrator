package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const runLabel = "run-a"

// runFixture is a service with workers in runs and a clock and timers the
// test drives.
type runFixture struct {
	*bundleFixture
	timersMu sync.Mutex
	timers   []runTimer
}

type runTimer struct {
	at  time.Time
	run func()
}

func newRunFixture(t *testing.T) *runFixture {
	t.Helper()
	f := &runFixture{bundleFixture: newBundleFixture(t)}
	f.useFakeTimers()
	return f
}

// useFakeTimers makes the service's timers fire only when the test moves
// the clock past them.
func (f *runFixture) useFakeTimers() {
	f.afterFunc = func(delay time.Duration, run func()) {
		f.timersMu.Lock()
		defer f.timersMu.Unlock()
		f.timers = append(f.timers, runTimer{at: f.now().Add(delay), run: run})
	}
}

// restartRun restarts the service on its state directory with the same
// workers' records, keeping the fake clock and timers.
func (f *runFixture) restartRun() {
	f.restart()
	f.useFakeTimers()
}

// advance moves the clock and fires the timers that are due.
func (f *runFixture) advance(by time.Duration) {
	f.mu.Lock()
	f.clock = f.clock.Add(by)
	f.mu.Unlock()
	f.timersMu.Lock()
	var due []func()
	f.timers = slices.DeleteFunc(f.timers, func(timer runTimer) bool {
		if timer.at.After(f.clock) {
			return false
		}
		due = append(due, timer.run)
		return true
	})
	f.timersMu.Unlock()
	for _, run := range due {
		run()
	}
}

// addWorker adds a ready worker of owner in the run label.
func (f *runFixture) addWorker(id, owner, label string) *workerRun {
	f.mu.Lock()
	defer f.mu.Unlock()
	run := &workerRun{worker: Worker{ID: id, Role: readOnly, Status: ready, Repository: f.t.TempDir(),
		WorkerIdentity: WorkerIdentity{Name: id, RunLabel: label}, WorkerOwner: WorkerOwner{OwnerID: owner}}, wake: make(chan struct{}, 1)}
	f.workers = append(f.workers, run)
	return run
}

// work gives the worker a running request.
func (f *runFixture) work(workerID, requestID string) *requestRun {
	f.mu.Lock()
	defer f.mu.Unlock()
	run, err := f.workerLocked(workerID)
	if err != nil {
		f.t.Fatal(err)
	}
	request := &requestRun{request: Request{Receipt: Receipt{WorkerID: workerID, RequestID: requestID}, Status: working}, done: make(chan struct{})}
	request.cancelContext, request.cancel = context.WithCancel(f.t.Context())
	f.t.Cleanup(request.cancel)
	run.worker.Status = working
	run.active = request
	addFixtureRequest(f.t, f.Service, run, request)
	f.notifyDeliveryLocked()
	return request
}

// end finishes the worker's running request with the status.
func (f *runFixture) end(workerID, status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	run, err := f.workerLocked(workerID)
	if err != nil {
		f.t.Fatal(err)
	}
	request := run.active
	request.request.Status, request.request.FinishedAt = status, f.clock
	request.request.Reply = "Reply of " + request.request.RequestID
	run.active, run.worker.Status = nil, ready
	if err := f.writeRecord(run.worker, request.request); err != nil {
		f.t.Fatal(err)
	}
	f.notifyDeliveryLocked()
}

// finishNow adds a finished request to the worker at the current clock.
func (f *runFixture) finishNow(workerID, requestID string) {
	f.work(workerID, requestID)
	f.end(workerID, completed)
}

func (f *runFixture) relabel(workerID, label string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	run, err := f.workerLocked(workerID)
	if err != nil {
		f.t.Fatal(err)
	}
	run.worker.RunLabel = label
	f.notifyDeliveryLocked()
}

// waitRun runs a wait for a run in the background.
func (f *runFixture) waitRun(owner string, input RunWaitInput) <-chan runOutcome {
	outcome := make(chan runOutcome, 1)
	ctx, cancel := context.WithTimeout(f.t.Context(), 5*time.Second)
	go func() {
		defer cancel()
		bundle, err := f.WaitRun(ctx, owner, false, input)
		outcome <- runOutcome{bundle, err}
	}()
	return outcome
}

type runOutcome struct {
	bundle RunBundle
	err    error
}

// returned waits for the outcome.
func (f *runFixture) returned(outcome <-chan runOutcome) RunBundle {
	f.t.Helper()
	select {
	case result := <-outcome:
		if result.err != nil {
			f.t.Fatalf("wait for the run: %v", result.err)
		}
		return result.bundle
	case <-time.After(5 * time.Second):
		f.t.Fatal("the wait for the run did not return")
	}
	return RunBundle{}
}

// requireWaiting checks that the wait has not returned.
func (f *runFixture) requireWaiting(outcome <-chan runOutcome) {
	f.t.Helper()
	select {
	case result := <-outcome:
		f.t.Fatalf("the wait returned %+v, %v; want it to wait", result.bundle, result.err)
	case <-time.After(50 * time.Millisecond):
	}
}

func entryIDs(bundle RunBundle) []string {
	var ids []string
	for _, entry := range bundle.Entries {
		ids = append(ids, entry.RequestID)
	}
	return ids
}

func requireRunBundle(t *testing.T, bundle RunBundle, wokeFor string, ids ...string) {
	t.Helper()
	if bundle.WokeFor != wokeFor || !slices.Equal(entryIDs(bundle), ids) || (len(ids) == 0) != (bundle.BundleID == "") {
		t.Fatalf("bundle %q woke for %q with %v, want %q with %v", bundle.BundleID, bundle.WokeFor, entryIDs(bundle), wokeFor, ids)
	}
}

func TestAQuiescentRunReturnsItsFinishedRequestsInOneBundleUntilTheAck(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	for _, id := range []string{"worker_1", "worker_2", "worker_3"} {
		f.addWorker(id, bundleOwner, runLabel)
		f.work(id, "request_"+id)
	}
	waiting := f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true})

	f.end("worker_1", completed)
	f.advance(20 * time.Second)
	f.end("worker_2", completed)
	f.requireWaiting(waiting)
	f.advance(30 * time.Second)
	f.end("worker_3", completed)
	first := f.returned(waiting)
	requireRunBundle(t, first, WokeForQuiescent, "request_worker_1", "request_worker_2", "request_worker_3")
	if !first.Quiescent {
		t.Fatalf("bundle = %+v, want quiescent", first)
	}

	// After the ack the run is quiescent with nothing new: an empty return.
	empty := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true, Ack: first.BundleID}))
	requireRunBundle(t, empty, WokeForQuiescent)
	if !empty.Quiescent {
		t.Fatalf("second wait = %+v, want quiescent", empty)
	}
}

func TestRunWaitNormalizesTheLabelForDeliveryAndRepeats(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_1", bundleOwner, "Release audit")
	f.addWorker("worker_2", bundleOwner, "Other run")
	f.finishNow("worker_1", "request_1")
	f.finishNow("worker_2", "request_2")
	input := RunWaitInput{RunLabel: " \x1b[31mRelease\x1b[0m\taudit\n", UntilQuiescent: true}

	first := f.returned(f.waitRun(bundleOwner, input))
	requireRunBundle(t, first, WokeForQuiescent, "request_1")
	if first.RunLabel != "Release audit" {
		t.Fatalf("run label = %q, want Release audit", first.RunLabel)
	}
	input.RunLabel = "Release audit"
	requireSameRunBundle(t, first, f.returned(f.waitRun(bundleOwner, input)))
	input.RunLabel = "\x1b[31m \t\x1b[0m"
	if _, err := f.WaitRun(t.Context(), bundleOwner, false, input); !errors.Is(err, ErrRunWaitInput) {
		t.Fatalf("wait with a label that normalizes to empty = %v, want an invalid label", err)
	}
}

func TestARunWaitWithoutTheAckReturnsTheSameBundleAgain(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_1", bundleOwner, runLabel)
	f.finishNow("worker_1", "request_1")
	first := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true}))

	f.restartRun()
	again := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true}))
	if again.BundleID != first.BundleID || !again.Repeat || again.WokeFor != WokeForRepeat || !slices.Equal(entryIDs(again), entryIDs(first)) {
		t.Fatalf("wait without the ack = %+v, want %q again", again, first.BundleID)
	}
}

func TestAReviewCorrectionHoldOrQueuedFollowUpKeepsTheRunBusy(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		busy  func(*runFixture, *workerRun)
		cause string
	}{
		{"running review", func(f *runFixture, run *workerRun) {
			f.requests["request_1"].request.Review = &Review{WriterRequestID: "request_1", Status: reviewPending}
		}, busyReview},
		{"correction hold", func(f *runFixture, run *workerRun) {
			f.requests["request_1"].request.Correction = &CorrectionLoop{Rounds: []CorrectionRound{{WriterRequestID: "request_1"}}, StartsAt: f.clock.Add(time.Minute)}
		}, busyCorrection},
		{"failed check that starts a correction round", func(f *runFixture, run *workerRun) {
			f.requests["request_1"].request.Check = &CheckRun{Status: "failed"}
			f.requests["request_1"].request.Correction = &CorrectionLoop{Rounds: []CorrectionRound{{WriterRequestID: "request_1"}}}
		}, busyCorrection},
		{"queued follow-up", func(f *runFixture, run *workerRun) {
			run.queue = append(run.queue, &requestRun{request: Request{Receipt: Receipt{WorkerID: run.worker.ID, RequestID: "request_2"}, Status: queued}})
		}, busyQueued},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newRunFixture(t)
			run := f.addWorker("worker_1", bundleOwner, runLabel)
			f.finishNow("worker_1", "request_1")
			f.mu.Lock()
			test.busy(f, run)
			f.mu.Unlock()

			waiting := f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true, TimeoutSeconds: 60})
			f.requireWaiting(waiting)
			f.advance(time.Minute)
			timedOut := f.returned(waiting)
			requireRunBundle(t, timedOut, WokeForTimeout, "request_1")
			if timedOut.Quiescent || len(timedOut.Busy) != 1 || !slices.Contains(timedOut.Busy[0].Reasons, test.cause) {
				t.Fatalf("timed-out wait = %+v, want the worker busy with %s", timedOut, test.cause)
			}
		})
	}
}

func TestAQuestionWakesTheRunWaitAtOnceWithTheFinishedRequests(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_1", bundleOwner, runLabel)
	f.addWorker("worker_2", bundleOwner, runLabel)
	f.finishNow("worker_1", "request_1")
	asking := f.work("worker_2", "request_2")
	waiting := f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true, DebounceSeconds: 20})
	f.requireWaiting(waiting)

	f.ask(asking)
	bundle := f.returned(waiting)
	requireRunBundle(t, bundle, WokeForQuestion, "request_2", "request_1")
	if !bundle.Entries[0].AwaitingAnswer || len(bundle.Entries[0].Questions) != 1 {
		t.Fatalf("question entry = %+v, want the question", bundle.Entries[0])
	}
}

func TestAStallAndAFailureWakeTheRunWaitAtOnceButACancelDoesNot(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_1", bundleOwner, runLabel)
	f.addWorker("worker_2", bundleOwner, runLabel)
	f.work("worker_1", "request_1")
	f.work("worker_2", "request_2")
	waiting := f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true})

	f.end("worker_1", canceled)
	f.requireWaiting(waiting)
	f.end("worker_2", failed)
	failure := f.returned(waiting)
	requireRunBundle(t, failure, WokeForFailure, "request_2", "request_1")

	f.stall(f.work("worker_2", "request_3"))
	stall := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true, Ack: failure.BundleID}))
	requireRunBundle(t, stall, WokeForStall, "request_3")
	if stall.Entries[0].Stalled == nil {
		t.Fatalf("stall entry = %+v, want the stall", stall.Entries[0])
	}
}

func TestAConfirmedStallKeepsTheRunWaitingUntilTheTimeoutWhichNamesIt(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_1", bundleOwner, runLabel)
	f.addWorker("worker_2", bundleOwner, runLabel)
	f.finishNow("worker_1", "request_1")
	f.stall(f.work("worker_2", "request_2"))
	stall := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true}))
	requireRunBundle(t, stall, WokeForStall, "request_2", "request_1")

	waiting := f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true, TimeoutSeconds: 600, Ack: stall.BundleID})
	f.requireWaiting(waiting)
	f.advance(599 * time.Second)
	f.requireWaiting(waiting)
	f.advance(time.Second)
	timedOut := f.returned(waiting)
	requireRunBundle(t, timedOut, WokeForTimeout)
	if len(timedOut.Busy) != 1 || timedOut.Busy[0].WorkerID != "worker_2" || !slices.Equal(timedOut.Busy[0].Reasons, []string{busyStalled}) {
		t.Fatalf("timeout = %+v, want worker_2 named as stalled", timedOut)
	}
}

func TestEventsCloseTogetherReturnTogetherAfterTheDebounce(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_1", bundleOwner, runLabel)
	f.addWorker("worker_2", bundleOwner, runLabel)
	f.addWorker("worker_3", bundleOwner, runLabel)
	f.work("worker_1", "request_1")
	f.work("worker_2", "request_2")
	f.work("worker_3", "request_3")

	waiting := f.waitAnyDebounced(20 * time.Second)
	f.end("worker_1", completed)
	f.advance(5 * time.Second)
	f.end("worker_2", completed)
	f.advance(14 * time.Second)
	f.requireAnyWaiting(waiting)
	f.advance(time.Second)
	requireBundle(t, f.anyReturned(waiting), false, "request_1", "request_2")

	// Without the debounce the first event returns at once.
	ack := f.wait(bundleOwner, "")
	f.finishNow("worker_3", "request_4")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	bundle, err := f.WaitAnyBundle(ctx, bundleOwner, ack.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	requireBundle(t, bundle, false, "request_4")
}

func TestAQuestionIsNotDelayedByTheDebounce(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_1", bundleOwner, runLabel)
	f.addWorker("worker_2", bundleOwner, runLabel)
	f.work("worker_1", "request_1")
	asking := f.work("worker_2", "request_2")
	waiting := f.waitAnyDebounced(20 * time.Second)
	f.end("worker_1", completed)
	f.requireAnyWaiting(waiting)

	f.ask(asking)
	bundle := f.anyReturned(waiting)
	if len(bundle.Statuses) != 2 {
		t.Fatalf("bundle = %v, want the finished request and the question", requestIDs(bundle))
	}
}

func TestTwoWaitsOfOneOwnerOnARunNeverPutAResultInTwoBundles(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_1", bundleOwner, runLabel)
	f.addWorker("worker_2", bundleOwner, runLabel)
	f.addWorker("worker_3", bundleOwner, runLabel)
	f.work("worker_1", "request_1")
	f.work("worker_2", "request_2")
	f.work("worker_3", "request_3")
	first := f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, DebounceSeconds: 20})
	second := f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, DebounceSeconds: 20})
	f.requireWaiting(first)
	f.requireWaiting(second)

	f.end("worker_1", completed)
	f.end("worker_2", completed)
	f.advance(20 * time.Second)
	one, two := f.returned(first), f.returned(second)
	if one.Repeat {
		one, two = two, one
	}
	requireRunBundle(t, one, WokeForEvent, "request_1", "request_2")
	requireSameRunBundle(t, one, two)
	requireRunBusy(t, two, RunBusy{WorkerID: "worker_3", WorkerName: "worker_3", RequestID: "request_3", Reasons: []string{"working"}})
	f.end("worker_3", completed)
	next := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, Ack: one.BundleID}))
	requireRunBundle(t, next, WokeForEvent, "request_3")
}

func TestTwoOwnersOfOneRunLabelSeeOnlyTheirOwnWorkers(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_mine", bundleOwner, runLabel)
	f.addWorker("worker_theirs", otherOwner, runLabel)
	f.addWorker("worker_unowned", "", runLabel)
	f.work("worker_theirs", "request_theirs")
	f.work("worker_unowned", "request_unowned")
	f.finishNow("worker_mine", "request_mine")

	mine := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true}))
	requireRunBundle(t, mine, WokeForQuiescent, "request_mine")

	theirs := f.waitRun(otherOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true})
	f.requireWaiting(theirs)
	f.end("worker_theirs", completed)
	requireRunBundle(t, f.returned(theirs), WokeForQuiescent, "request_theirs")
}

func TestAnUnconfirmedBundleOfOneRunGoesOnlyToWaitsThatCoverIt(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_a", bundleOwner, runLabel)
	f.addWorker("worker_b", bundleOwner, "run-b")
	f.finishNow("worker_a", "request_a")
	sent := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true}))

	other := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: "run-b", UntilQuiescent: true}))
	requireRunBundle(t, other, WokeForQuiescent)
	again := f.wait(bundleOwner, "")
	if again.ID != sent.BundleID || !again.Repeat {
		t.Fatalf("wait --any = %+v, want the run bundle %q again", again, sent.BundleID)
	}
	all := f.returned(f.waitRun(bundleOwner, RunWaitInput{}))
	if all.BundleID != sent.BundleID || !all.Repeat {
		t.Fatalf("wait for all runs = %+v, want the run bundle %q again", all, sent.BundleID)
	}
}

func TestAReviewThatEndsAfterItsWritersEntryComesAsAnUpdate(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_writer", bundleOwner, runLabel)
	f.finishNow("worker_writer", "request_writer")
	reviewer := f.addWorker("worker_reviewer", bundleOwner, runLabel)
	f.mu.Lock()
	reviewer.worker.ReviewOf = "request_writer"
	f.requests["request_writer"].request.Review = &Review{WriterRequestID: "request_writer", Status: reviewPending}
	f.mu.Unlock()
	review := f.work("worker_reviewer", "request_review")
	f.mu.Lock()
	review.request.Review = &Review{WriterRequestID: "request_writer", Status: reviewPending}
	f.mu.Unlock()

	early := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel}))
	requireRunBundle(t, early, WokeForEvent, "request_writer")
	if review := early.Entries[0].Review; review == nil || review.Status != reviewPending {
		t.Fatalf("writer entry = %+v, want its review pending", early.Entries[0])
	}

	waiting := f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true, Ack: early.BundleID})
	f.mu.Lock()
	review.request.Review = &Review{WriterRequestID: "request_writer", Status: reviewFindings, Findings: []ReviewFinding{{Message: "Fix it"}}}
	f.requests["request_writer"].request.Review.Status = reviewFindings
	reviewer.worker.Closed = true
	f.mu.Unlock()
	f.end("worker_reviewer", completed)
	verdict := f.returned(waiting)
	requireRunBundle(t, verdict, WokeForQuiescent, "request_review")
	update := verdict.Entries[0]
	if update.UpdateOf != "request_writer" || update.Kind != "review" || update.Review == nil || update.Review.Status != reviewFindings || update.Review.Findings != 1 {
		t.Fatalf("update entry = %+v, want the review verdict under the writer", update)
	}
}

func TestAReviewThatEndsWithItsWriterIsInsideTheWritersEntry(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_writer", bundleOwner, runLabel)
	f.finishNow("worker_writer", "request_writer")
	reviewer := f.addWorker("worker_reviewer", bundleOwner, runLabel)
	f.mu.Lock()
	reviewer.worker.ReviewOf = "request_writer"
	reviewer.worker.Closed = true
	f.mu.Unlock()
	f.finishNow("worker_reviewer", "request_review")
	f.mu.Lock()
	f.requests["request_review"].request.Review = &Review{WriterRequestID: "request_writer", Status: reviewClean}
	f.mu.Unlock()

	bundle := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true}))
	requireRunBundle(t, bundle, WokeForQuiescent, "request_writer")
	if !slices.Equal(bundle.Entries[0].Reviews, []string{"request_review"}) {
		t.Fatalf("writer entry = %+v, want the review inside it", bundle.Entries[0])
	}
	f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true, Ack: bundle.BundleID}))
	if !f.delivered("request_review") {
		t.Fatal("the ack did not deliver the review inside the writer's entry")
	}
}

func TestATimeoutWithNothingFinishedReturnsNoBundle(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_1", bundleOwner, runLabel)
	f.work("worker_1", "request_1")
	waiting := f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true, TimeoutSeconds: 30})
	f.requireWaiting(waiting)
	f.advance(30 * time.Second)
	timedOut := f.returned(waiting)
	requireRunBundle(t, timedOut, WokeForTimeout)
	if timedOut.Quiescent || len(timedOut.Busy) != 1 {
		t.Fatalf("timeout = %+v, want the working request named", timedOut)
	}
	if bundles, _ := f.bundlesOf(bundleOwner); bundles != 0 {
		t.Fatalf("an empty return left %d bundles", bundles)
	}
}

func TestARelabeledWorkerNoLongerKeepsTheRunBusy(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_1", bundleOwner, runLabel)
	f.addWorker("worker_2", bundleOwner, runLabel)
	f.finishNow("worker_1", "request_1")
	f.work("worker_2", "request_2")
	waiting := f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true})
	f.requireWaiting(waiting)

	f.relabel("worker_2", "run-b")
	requireRunBundle(t, f.returned(waiting), WokeForQuiescent, "request_1")
}

func TestARunLabelWithoutWorkersIsRefusedAfterTheAck(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_1", bundleOwner, runLabel)
	f.finishNow("worker_1", "request_1")
	sent := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel}))

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, err := f.WaitRun(ctx, bundleOwner, false, RunWaitInput{RunLabel: "run-unknown", Ack: sent.BundleID})
	if !errors.Is(err, ErrNoRunWorkers) || !strings.Contains(err.Error(), "run-unknown") {
		t.Fatalf("wait for an unknown label = %v, want it refused with the label", err)
	}
	if !f.delivered("request_1") {
		t.Fatal("the refused wait did not apply its ack")
	}
	if _, err := f.WaitRun(ctx, otherOwner, false, RunWaitInput{RunLabel: runLabel}); !errors.Is(err, ErrNoRunWorkers) {
		t.Fatalf("another owner's wait for the label = %v, want it refused", err)
	}
	if _, err := f.WaitRun(ctx, "", false, RunWaitInput{RunLabel: runLabel}); !errors.Is(err, ErrNoConversation) {
		t.Fatalf("a wait without a conversation = %v, want it refused", err)
	}
}

func TestAWaitWithoutUntilQuiescentBlocksOnAnIdleOwnerLikeWaitAny(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_1", bundleOwner, runLabel)

	// Without run_label and until_quiescent it is the MCP form of wait --any:
	// a quiescent run is no event.
	waiting := f.waitRun(bundleOwner, RunWaitInput{})
	f.requireWaiting(waiting)
	f.finishNow("worker_1", "request_1")
	requireRunBundle(t, f.returned(waiting), WokeForEvent, "request_1")
}

func TestAWaitWithoutUntilQuiescentEndsAtItsTimeoutWithNothingToReturn(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_1", bundleOwner, runLabel)

	waiting := f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, TimeoutSeconds: 30})
	f.requireWaiting(waiting)
	f.advance(30 * time.Second)
	requireRunBundle(t, f.returned(waiting), WokeForTimeout)
}

func TestARunOfClosedWorkersIsQuiescent(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	run := f.addWorker("worker_1", bundleOwner, runLabel)
	f.finishNow("worker_1", "request_1")
	f.mu.Lock()
	run.worker.Closed = true
	f.mu.Unlock()
	requireRunBundle(t, f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true})), WokeForQuiescent, "request_1")
}

func TestAPrivateSessionWaitsForAllItsWorkersUnderItsSessionID(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_1", "", runLabel)
	f.finishNow("worker_1", "request_1")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	bundle, err := f.WaitRun(ctx, "session-1", true, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true})
	if err != nil {
		t.Fatal(err)
	}
	requireRunBundle(t, bundle, WokeForQuiescent, "request_1")
	if _, err := f.WaitRun(ctx, "session-1", true, RunWaitInput{UntilQuiescent: true, Ack: bundle.BundleID}); err != nil {
		t.Fatalf("ack under the session ID = %v", err)
	}
	if !f.delivered("request_1") {
		t.Fatal("the private ack did not deliver the request")
	}
}

func TestRunWaitBudgetsStoredToolOutputAndReplaysAfterRestart(t *testing.T) {
	previous := runBundleStorageBudget
	runBundleStorageBudget = 4500
	t.Cleanup(func() { runBundleStorageBudget = previous })
	for _, test := range []struct {
		name          string
		brief         bool
		oversizeFirst bool
	}{
		{name: "full"},
		{name: "brief", brief: true},
		{name: "brief with an oversized first unit", brief: true, oversizeFirst: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newRunFixture(t)
			f.addWorker("worker_1", bundleOwner, runLabel)
			for i, id := range []string{"request_a", "request_b", "request_c"} {
				f.finishNow("worker_1", id)
				size := 500
				if i == 0 && test.oversizeFirst {
					size = 1000
				}
				request := &f.requests[id].request
				request.ToolGroups = []ToolGroup{{Kind: "exec", Status: completed, Output: strings.Repeat("<", size)}}
				if err := f.writeRecord(f.requestWorkerLocked(*request), *request); err != nil {
					t.Fatal(err)
				}
			}
			input := RunWaitInput{RunLabel: runLabel, UntilQuiescent: true, Brief: test.brief}
			first := f.returned(f.waitRun(bundleOwner, input))
			requireRunBundle(t, first, WokeForQuiescent, "request_a")
			if !first.More {
				t.Fatal("expected tool output above the stored JSON budget to leave more results")
			}
			f.restartRun()
			repeat := f.returned(f.waitRun(bundleOwner, input))
			requireSameRunBundle(t, first, repeat)
			if !repeat.More {
				t.Fatal("the stored bundle lost its more flag")
			}
			input.Ack = repeat.BundleID
			second := f.returned(f.waitRun(bundleOwner, input))
			requireRunBundle(t, second, WokeForQuiescent, "request_b")
			if !second.More {
				t.Fatal("the second bundle should leave a result for the next wait")
			}
			input.Ack = second.BundleID
			last := f.returned(f.waitRun(bundleOwner, input))
			requireRunBundle(t, last, WokeForQuiescent, "request_c")
			if last.More {
				t.Fatal("the last bundle should have no further results")
			}
		})
	}
}

func TestTenLongRepliesStayUnderTheBudgetAndTheRestComesNext(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_1", bundleOwner, runLabel)
	var all []string
	for i := range 10 {
		id := "request_" + string(rune('a'+i))
		all = append(all, id)
		f.finishNow("worker_1", id)
		f.mu.Lock()
		f.requests[id].request.Reply = strings.Repeat("A long reply. ", 1000)
		f.mu.Unlock()
	}

	var got []string
	var ack string
	for range 10 {
		bundle := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true, Ack: ack}))
		if ack == "" {
			if !bundle.More {
				t.Fatal("the first bundle did not leave any of the long replies for the next wait")
			}
			again := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true}))
			requireSameRunBundle(t, bundle, again)
			requireRunBusy(t, again)
		}
		size := 0
		for _, entry := range bundle.Entries {
			size += len(mustJSON(t, entry))
			if !entry.ReplyTruncated {
				t.Fatalf("entry %s carries its whole long reply", entry.RequestID)
			}
		}
		if size > RunBundleBudget {
			t.Fatalf("bundle entries take %d bytes, over the budget %d", size, RunBundleBudget)
		}
		got = append(got, entryIDs(bundle)...)
		ack = bundle.BundleID
		if !bundle.More {
			break
		}
		if len(got) == 10 {
			t.Fatal("the last bundle says more")
		}
	}
	if !slices.Equal(got, all) {
		t.Fatalf("bundles returned %v, want %v", got, all)
	}
}

func TestRunBundleBoundsFailureDetailsAndKeepsCounts(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_1", bundleOwner, runLabel)
	const requestID = "request_1"
	f.finishNow("worker_1", requestID)
	f.mu.Lock()
	request := &f.requests[requestID].request
	request.Reply = strings.Repeat("<", 3000)
	for range 100 {
		request.ToolGroups = append(request.ToolGroups, ToolGroup{
			Kind: "exec", Call: "make " + strings.Repeat("<", 300), Status: failed,
			Output: strings.Repeat("<", 500),
		})
	}
	f.mu.Unlock()

	bundle := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true}))
	requireRunBundle(t, bundle, WokeForQuiescent, requestID)
	data := mustJSON(t, bundle)
	if len(data) >= RunBundleBudget {
		t.Fatalf("run bundle has %d bytes", len(data))
	}
	var response struct {
		Entries []struct {
			StepSummary struct {
				Failed   int               `json:"failed_steps"`
				Failures []json.RawMessage `json:"failures"`
				Omitted  int               `json:"failures_omitted"`
			} `json:"step_summary"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(data, &response); err != nil {
		t.Fatal(err)
	}
	summary := response.Entries[0].StepSummary
	if summary.Failed != 100 || len(summary.Failures) != 3 || summary.Omitted != 97 {
		t.Fatalf("run bundle failure counts = %+v", summary)
	}
}

func TestALeftoverOfTheBudgetReturnsWithoutTheDebounce(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_1", bundleOwner, runLabel)
	f.addWorker("worker_2", bundleOwner, runLabel)
	f.work("worker_2", "request_busy")
	for i := range 10 {
		id := "request_" + string(rune('a'+i))
		f.finishNow("worker_1", id)
		f.mu.Lock()
		f.requests[id].request.Reply = strings.Repeat("A long reply. ", 1000)
		f.mu.Unlock()
	}

	first := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, DebounceSeconds: 0}))
	if !first.More {
		t.Fatalf("first bundle = %v, want more", entryIDs(first))
	}
	next := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, DebounceSeconds: 20, Ack: first.BundleID}))
	if next.WokeFor != WokeForEvent || len(next.Entries) == 0 {
		t.Fatalf("next bundle = %+v, want the rest at once", next)
	}
}

// ask gives the request a pending question.
func (f *runFixture) ask(request *requestRun) {
	f.mu.Lock()
	run, err := f.workerLocked(request.request.WorkerID)
	f.mu.Unlock()
	if err != nil {
		f.t.Fatal(err)
	}
	f.questionObserver(run, request).Pending("server", []worker.QuestionPrompt{{ID: "text", Question: "Which branch?"}},
		func(worker.QuestionAnswers) error { return nil }, nil)
}

// stall makes the running request's runtime silent past the stall limit.
func (f *runFixture) stall(request *requestRun) {
	f.mu.Lock()
	defer f.mu.Unlock()
	request.watching, request.lastEvent = true, time.Now().Add(-time.Hour)
	request.quietEpisode++
	request.stalled, request.stalledAt = true, time.Now()
	f.notifyDeliveryLocked()
}

// waitAnyDebounced runs a wait --any with the debounce in the background.
func (f *runFixture) waitAnyDebounced(debounce time.Duration) <-chan anyOutcome {
	outcome := make(chan anyOutcome, 1)
	ctx, cancel := context.WithTimeout(f.t.Context(), 5*time.Second)
	go func() {
		defer cancel()
		bundle, err := f.WaitAnyBundle(ctx, bundleOwner, "", debounce)
		outcome <- anyOutcome{bundle, err}
	}()
	return outcome
}

type anyOutcome struct {
	bundle DeliveryBundle
	err    error
}

func (f *runFixture) anyReturned(outcome <-chan anyOutcome) DeliveryBundle {
	f.t.Helper()
	select {
	case result := <-outcome:
		if result.err != nil {
			f.t.Fatalf("wait --any: %v", result.err)
		}
		return result.bundle
	case <-time.After(5 * time.Second):
		f.t.Fatal("wait --any did not return")
	}
	return DeliveryBundle{}
}

func (f *runFixture) requireAnyWaiting(outcome <-chan anyOutcome) {
	f.t.Helper()
	select {
	case result := <-outcome:
		f.t.Fatalf("wait --any returned %v, %v; want it to wait", requestIDs(result.bundle), result.err)
	case <-time.After(50 * time.Millisecond):
	}
}

// bundlesOf counts the owner's unconfirmed bundles and the bundle files.
func (f *runFixture) bundlesOf(owner string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	count := 0
	for _, bundle := range f.bundles {
		if bundle.Owner == owner {
			count++
		}
	}
	entries, err := os.ReadDir(f.bundleDirectoryPath())
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "bundle_") {
			count++
		}
	}
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return count, err
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
