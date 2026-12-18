package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// StopEndsSession lets the scripted runtimes of the review and check tests
// take an interrupt: they keep their session as far as a test cares.
func (scriptedReviewRuntime) StopEndsSession(worker.Descriptor) string { return "" }

// keptSession is a session that survives every turn, like Codex's.
type keptSession struct {
	id     int
	done   <-chan struct{}
	closed atomic.Bool
}

func (s *keptSession) Close()                         { s.closed.Store(true) }
func (s *keptSession) Reusable() bool                 { return !s.closed.Load() }
func (s *keptSession) StopBackgroundTerminals() error { return nil }
func (s *keptSession) WaitForWork(work <-chan struct{}) bool {
	select {
	case <-work:
		return s.Reusable()
	case <-s.done:
		return false
	}
}

// interruptBackend runs requests that finish when the test sends a reply or
// when the request is canceled, and keeps one session for all of them.
type interruptBackend struct {
	// ends is what StopEndsSession answers; "" keeps the session.
	ends string
	runs chan interruptRun
	// replies finish the running request normally; failures fail it.
	replies  chan string
	failures chan error
	opened   *atomic.Int32
	done     <-chan struct{}
	// finishCancel holds the canceled turn open until the test releases it.
	finishCancel <-chan struct{}
}

type interruptRun struct {
	request worker.Request
	session worker.Session
}

func newInterruptBackend(t *testing.T, ends string) interruptBackend {
	return interruptBackend{ends: ends, runs: make(chan interruptRun, 8), replies: make(chan string, 8), failures: make(chan error, 8),
		opened: new(atomic.Int32), done: t.Context().Done()}
}

func (interruptBackend) ModelChange() worker.ModelChange { return (&codex.Backend{}).ModelChange() }

func (interruptBackend) PreparesAtStart() bool { return false }

func (interruptBackend) Open(context.Context, context.Context, worker.Descriptor, string, string) (worker.Session, worker.OpenInfo, error) {
	return nil, worker.OpenInfo{}, errors.New("the fixture opens sessions inside Run")
}

func (b interruptBackend) StopEndsSession(worker.Descriptor) string { return b.ends }

func (b interruptBackend) Run(session worker.Session, req worker.Request) (worker.Session, string, error) {
	if session == nil {
		session = &keptSession{id: int(b.opened.Add(1)), done: b.done}
	}
	b.runs <- interruptRun{request: req, session: session}
	select {
	case reply := <-b.replies:
		return session, reply, nil
	case err := <-b.failures:
		return session, "", err
	case <-req.Cancel.Done():
		if b.finishCancel != nil {
			select {
			case <-b.finishCancel:
			case <-req.Service.Done():
			}
		}
		return session, "Partial: " + req.Task, nil
	case <-req.Service.Done():
		return session, "", worker.ErrInterrupted
	}
}

type interruptFixture struct {
	*testing.T
	*Service
	backend  interruptBackend
	receipt  Receipt
	owner    WorkerOwner
	checkout string
}

// startInterruptFixture starts a writer owned by a conversation, on a backend
// that ends its session on a stop only when ends says so, and waits until the
// first request runs.
func startInterruptFixture(t *testing.T, ends string, input StartInput) *interruptFixture {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	service, err := NewService(ctx, t.TempDir(), "", "")
	if err != nil {
		stop()
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(); service.WaitForShutdown() })
	backend := newInterruptBackend(t, ends)
	service.backends.Register(worker.Codex, backend)
	f := &interruptFixture{T: t, Service: service, backend: backend, owner: WorkerOwner{OwnerID: "owner", OwnerLabel: "Interrupt project"}}
	input.Repository, input.Role, input.WorkerOwner = initStartupTestRepository(t), writing, f.owner
	if input.Task == "" {
		input.Task = "First task"
	}
	if f.receipt, err = service.Start(input); err != nil {
		t.Fatal(err)
	}
	f.checkout = f.run().request.Checkout
	return f
}

func (f *interruptFixture) run() interruptRun {
	f.Helper()
	select {
	case run := <-f.backend.runs:
		return run
	case <-time.After(10 * time.Second):
		fatalWithStacks(f, "timed out waiting for a request to run")
	}
	return interruptRun{}
}

func (f *interruptFixture) noRun() {
	f.Helper()
	select {
	case run := <-f.backend.runs:
		f.Fatalf("unexpected run: %.80s", run.request.Task)
	case <-time.After(300 * time.Millisecond):
	}
}

func (f *interruptFixture) wait(id string) RequestStatus {
	f.Helper()
	ctx, cancel := context.WithTimeout(f.Context(), 10*time.Second)
	defer cancel()
	status, err := f.WaitStatus(ctx, id)
	if err != nil {
		f.Fatal(err)
	}
	return status
}

func (f *interruptFixture) submit(task string, delivery DeliveryMode) Receipt {
	f.Helper()
	receipt, err := f.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: task, Delivery: delivery, WorkerOwner: f.owner}, Coordinator)
	if err != nil {
		f.Fatal(err)
	}
	return receipt
}

func (f *interruptFixture) status(id string) RequestStatus {
	f.Helper()
	status, err := f.Status(id)
	if err != nil {
		f.Fatal(err)
	}
	return status
}

func TestInterruptStopsTheRunningRequestAndStartsTheMessageAtOnce(t *testing.T) {
	t.Parallel()
	f := startInterruptFixture(t, "", StartInput{Commit: worker.CommitAuto})
	tree := f.Snapshot().Workers[0].Worktree
	gitFixture(t, tree.Path, "config", "--local", "user.name", "Fixture")
	gitFixture(t, tree.Path, "config", "user.email", "fixture@example.invalid")
	head := gitFixture(t, tree.Path, "rev-parse", "HEAD")
	firstRun := f.receipt.RequestID
	if err := os.WriteFile(filepath.Join(f.checkout, "partial.txt"), []byte("half done"), 0600); err != nil {
		t.Fatal(err)
	}
	queued := f.submit("Queued message", "")

	interrupting := f.submit("Interrupting message", DeliveryInterrupt)

	if interrupting.InterruptedRequestID != firstRun || interrupting.WorkerID != f.receipt.WorkerID {
		t.Fatalf("receipt = %+v, want the interrupted request %s on the same worker", interrupting, firstRun)
	}
	second := f.run()
	if !strings.Contains(second.request.Task, "Interrupting message") {
		t.Fatalf("the next turn was %q, not the interrupting message", second.request.Task)
	}
	interrupted := f.status(firstRun)
	if interrupted.Status != canceled || interrupted.InterruptedBy != interrupting.RequestID || !interrupted.Incomplete() {
		t.Fatalf("interrupted request = %+v", interrupted)
	}
	source := interrupted.cancelSource()
	if source == nil || source.Source != CancelFromCoordinator || source.Action != interruptAction || source.OwnerLabel != f.owner.OwnerLabel {
		t.Fatalf("cancel source = %+v", source)
	}
	if got := interrupted.CancelSummary(); !strings.Contains(got, "interrupted by a new message") || !strings.Contains(got, interrupting.RequestID) {
		t.Fatalf("summary = %q", got)
	}
	if interrupted.WIPCommit != "" || interrupted.WIPMessage != "" || gitFixture(t, tree.Path, "rev-parse", "HEAD") != head {
		t.Fatalf("interrupt made a WIP commit: %+v", interrupted)
	}
	if got := gitFixture(t, tree.Path, "status", "--porcelain"); got != "?? partial.txt" {
		t.Fatalf("the worktree lost the partial changes: %q", got)
	}

	// The queued message stays queued behind the new one, and the same worker
	// continues in the same session.
	if status := f.status(queued.RequestID); status.Status != "queued" {
		t.Fatalf("queued message = %q, want queued while the interrupting message runs", status.Status)
	}
	f.backend.replies <- "Interrupting reply"
	if status := f.wait(interrupting.RequestID); status.Status != completed || status.Reply != "Interrupting reply" {
		t.Fatalf("interrupting request = %+v", status)
	}
	third := f.run()
	if !strings.Contains(third.request.Task, "Queued message") {
		t.Fatalf("after the interrupting request the worker ran %q", third.request.Task)
	}
	f.backend.replies <- "Queued reply"
	if status := f.wait(queued.RequestID); status.Status != completed {
		t.Fatalf("queued request = %+v", status)
	}
	if second.session != third.session || third.session.(*keptSession).closed.Load() || f.backend.opened.Load() != 1 {
		t.Fatalf("the worker did not keep its session: %d opened", f.backend.opened.Load())
	}
}

func TestQueuedMessageSeesTheMessageThatRanAheadOfItInItsConversation(t *testing.T) {
	t.Parallel()
	f := startInterruptFixture(t, "", StartInput{})
	queued := f.submit("Queued message", "")
	later := f.submit("Interrupting message", DeliveryInterrupt)
	f.run()

	f.mu.Lock()
	run, _ := f.workerLocked(f.receipt.WorkerID)
	sequence := f.requests[queued.RequestID].request.Sequence
	f.mu.Unlock()
	whileRunningAhead := f.conversationBefore(run, sequence)
	if strings.Contains(whileRunningAhead, "Queued message") || !strings.Contains(whileRunningAhead, "First task") {
		t.Fatalf("history of the message that runs ahead = %q", whileRunningAhead)
	}

	f.backend.replies <- "Interrupting reply"
	f.wait(later.RequestID)
	f.run()
	history := f.conversationBefore(run, sequence)
	first, second := strings.Index(history, "First task"), strings.Index(history, "Interrupting message")
	if first < 0 || second < first || !strings.Contains(history, "Interrupting reply") {
		t.Fatalf("history of the queued message = %q, want the interrupting message after the first", history)
	}
	if strings.Contains(history, "Queued message") {
		t.Fatalf("history of the queued message contains itself: %q", history)
	}
}

func TestSecondInterruptWhileTheFirstIsStoppingRunsBehindTheFirst(t *testing.T) {
	t.Parallel()
	f := startInterruptFixture(t, "", StartInput{})
	queued := f.submit("Queued message", "")
	first := f.submit("First interrupt", DeliveryInterrupt)
	second := f.submit("Second interrupt", DeliveryInterrupt)

	if second.InterruptedRequestID != "" {
		t.Fatalf("the second interrupt has nothing left to stop: %+v", second)
	}
	// The queued message ends the worker's work, so it stays the latest.
	if latest := f.status(queued.RequestID); latest.RequestID != f.Snapshot().Workers[0].LatestRequestID {
		t.Fatalf("latest request = %s, want the queued message %s", f.Snapshot().Workers[0].LatestRequestID, queued.RequestID)
	}

	var order []string
	for _, id := range []string{first.RequestID, second.RequestID, queued.RequestID} {
		run := f.run()
		_, task, _ := strings.Cut(run.request.Task, "\n\n")
		order = append(order, task)
		f.backend.replies <- "Done"
		f.wait(id)
	}
	if want := []string{"First interrupt", "Second interrupt", "Queued message"}; !slices.Equal(order, want) {
		t.Fatalf("order = %q, want %q", order, want)
	}
}

// The message is meant for the request that ran when it was accepted. If that
// request is gone and a queued one has started, the message waits for it at
// the front of the queue instead of stopping the wrong request.
func TestInterruptDoesNotStopARequestThatStartedAfterItsTargetFinished(t *testing.T) {
	t.Parallel()
	f := startInterruptFixture(t, "", StartInput{})
	f.submit("Queued message", "")

	f.mu.Lock()
	run, err := f.workerLocked(f.receipt.WorkerID)
	if err != nil {
		f.mu.Unlock()
		t.Fatal(err)
	}
	plan, err := f.planDeliveryLocked(run, SubmitInput{Delivery: DeliveryInterrupt, WorkerOwner: f.owner}, Coordinator)
	if err != nil || plan.target == nil {
		f.mu.Unlock()
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	// The target finishes and the queued request starts, before acceptance.
	next := run.queue[0]
	run.active, run.queue = next, run.queue[1:]
	request := f.newRequest(run.worker, "Message", Coordinator, submission{}, ReviewerOptions{})
	receipt, err := f.acceptLocked(run, run.worker, request, plan)
	canceled := next.isCanceled()
	queued := len(run.queue) == 1 && run.queue[0] == request
	f.mu.Unlock()

	if err != nil || receipt.InterruptedRequestID != "" || canceled || !queued {
		t.Fatalf("receipt = %+v, %v; the started request canceled = %v, message at the front of the queue = %v", receipt, err, canceled, queued)
	}
}

// A queued request with a correction review must keep working after a
// message was put ahead of it: it stays the latest request of its worker, so
// its correction loop does not stop as an intervening request.
func TestInterruptAheadOfAQueuedRequestLeavesItsCorrectionLoopRunning(t *testing.T) {
	t.Parallel()
	f := startCorrectionFixture(t, 1)
	f.reviewer.reply <- `{"verdict":"clean"}`
	f.wait(f.original.Review.ReviewerRequestID)
	submit := func(task string, delivery DeliveryMode, reviewer ReviewerOptions) Receipt {
		receipt, err := f.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: task, Delivery: delivery, Reviewer: reviewer, WorkerOwner: f.input.WorkerOwner}, Coordinator)
		if err != nil {
			t.Fatal(err)
		}
		return receipt
	}

	running := submit("Long task", "", ReviewerOptions{})
	f.turn(f.writer)
	queued := submit("Queued task with a review", "", reviewerWith(1))
	interrupting := submit("Interrupting task", DeliveryInterrupt, ReviewerOptions{})
	if latest := f.Snapshot().Workers[0].LatestRequestID; latest != queued.RequestID {
		t.Fatalf("latest request = %s, want the queued request %s", latest, queued.RequestID)
	}

	f.wait(running.RequestID)
	f.turn(f.writer)
	f.writer.reply <- "Interrupting task done"
	f.wait(interrupting.RequestID)
	f.turn(f.writer)
	f.edit("42")
	f.writer.reply <- "Queued task done"
	f.wait(queued.RequestID)
	time.Sleep(time.Second)
	f.turn(f.reviewer)
	f.reviewer.reply <- actionableVerdict
	status, _ := f.Status(queued.RequestID)
	result := f.wait(status.Correction.Rounds[0].ReviewerRequestID)
	// The loop is alive: it waits out the hold that follow-ups before the
	// review cause, instead of having stopped as an intervening request.
	if loop := result.Correction; loop == nil || loop.StopReason != "" || loop.StartsAt.IsZero() {
		t.Fatalf("the correction loop of the queued request = %+v", loop)
	}
}

func TestInterruptOnAnIdleWorkerIsAnOrdinarySubmit(t *testing.T) {
	t.Parallel()
	f := startInterruptFixture(t, "", StartInput{})
	f.backend.replies <- "Done"
	f.wait(f.receipt.RequestID)

	receipt := f.submit("Second task", DeliveryInterrupt)

	if receipt.InterruptedRequestID != "" {
		t.Fatalf("receipt names an interrupted request on an idle worker: %+v", receipt)
	}
	f.run()
	f.backend.replies <- "Second"
	if status := f.wait(receipt.RequestID); status.Status != completed {
		t.Fatalf("second request = %+v", status)
	}
	if first := f.status(f.receipt.RequestID); first.Status != completed || first.InterruptedBy != "" {
		t.Fatalf("first request = %+v", first)
	}
}

func TestInterruptIsRefusedWhereTheRunningRequestMustNotBeStopped(t *testing.T) {
	t.Parallel()
	f := startInterruptFixture(t, "", StartInput{})
	send := func(owner WorkerOwner, sender Sender) error {
		_, err := f.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Interrupting message", Delivery: DeliveryInterrupt, WorkerOwner: owner}, sender)
		return err
	}
	for _, test := range []struct {
		name   string
		owner  WorkerOwner
		sender Sender
		want   string
	}{
		{"another conversation", WorkerOwner{OwnerID: "other", OwnerLabel: "Other"}, Coordinator, "belongs to another conversation"},
		{"no conversation", WorkerOwner{}, Coordinator, "belongs to a conversation"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := send(test.owner, test.sender)
			if !errors.Is(err, ErrInterruptRefused) || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("interrupt = %v, want a refusal with %q", err, test.want)
			}
		})
	}
	if status := f.status(f.receipt.RequestID); status.Status != working || status.CanceledBy != nil {
		t.Fatalf("a refused interrupt stopped the request: %+v", status)
	}
	if len(f.List().Workers[0].RequestIDs) != 1 {
		t.Fatalf("a refused interrupt recorded a request: %v", f.List().Workers[0].RequestIDs)
	}

	t.Run("unknown delivery", func(t *testing.T) {
		_, err := f.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Message", Delivery: "later", WorkerOwner: f.owner}, Coordinator)
		if err == nil || !strings.Contains(err.Error(), `unknown delivery "later"`) {
			t.Fatalf("unknown delivery = %v", err)
		}
	})

	t.Run("the user may interrupt any worker", func(t *testing.T) {
		receipt, err := f.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "From the TUI", Delivery: DeliveryInterrupt}, User)
		if err != nil || receipt.InterruptedRequestID != f.receipt.RequestID {
			t.Fatalf("interrupt by the user = %+v, %v", receipt, err)
		}
		if got := f.wait(f.receipt.RequestID).cancelSource(); got == nil || got.Source != CancelFromTUI || got.Action != interruptAction {
			t.Fatalf("cancel source = %+v", got)
		}
	})
}

func TestInterruptIsRefusedForARuntimeThatEndsItsSessionOnAStop(t *testing.T) {
	t.Parallel()
	const reason = "this runtime ends its session when a turn is stopped"
	f := startInterruptFixture(t, reason, StartInput{})

	_, err := f.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Interrupting message", Delivery: DeliveryInterrupt, WorkerOwner: f.owner}, Coordinator)

	if !errors.Is(err, ErrInterruptRefused) || !strings.Contains(err.Error(), reason) || !strings.Contains(err.Error(), "queue") {
		t.Fatalf("interrupt = %v, want a refusal that names the reason and the queue", err)
	}
	if status := f.status(f.receipt.RequestID); status.Status != working || len(f.List().Workers[0].RequestIDs) != 1 {
		t.Fatalf("a refused interrupt changed the worker: %+v", status)
	}

	// The same message queues as before, and an idle worker takes the mode
	// like any submit.
	f.noRun()
	queued := f.submit("Queued instead", "")
	f.backend.replies <- "Done"
	f.wait(f.receipt.RequestID)
	f.run()
	f.backend.replies <- "Queued"
	f.wait(queued.RequestID)
	if _, err := f.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "On an idle worker", Delivery: DeliveryInterrupt, WorkerOwner: f.owner}, Coordinator); err != nil {
		t.Fatalf("interrupt on an idle worker = %v", err)
	}
}

func TestInterruptRetryReturnsTheOriginalReceiptWithoutInterruptingAgain(t *testing.T) {
	t.Parallel()
	f := startInterruptFixture(t, "", StartInput{})
	input := SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Interrupting message", Delivery: DeliveryInterrupt, SubmissionID: "interrupt-once", WorkerOwner: f.owner}
	first, err := f.Submit(input, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	f.run()

	replay, err := f.Submit(input, Coordinator)
	if err != nil || replay.RequestID != first.RequestID || replay.InterruptedRequestID != f.receipt.RequestID {
		t.Fatalf("replay = %+v, %v; first = %+v", replay, err, first)
	}
	f.noRun()
	if status := f.status(first.RequestID); status.Status != working {
		t.Fatalf("the retry stopped the interrupting request: %+v", status)
	}

	input.Delivery = ""
	if _, err := f.Submit(input, Coordinator); err == nil || !strings.Contains(err.Error(), "different submission") {
		t.Fatalf("the same ID with another delivery = %v", err)
	}
}

func TestInterruptDuringARestartHandOverIsRefused(t *testing.T) {
	t.Parallel()
	f := startInterruptFixture(t, "", StartInput{})
	f.mu.Lock()
	run, err := f.workerLocked(f.receipt.WorkerID)
	if err != nil {
		f.mu.Unlock()
		t.Fatal(err)
	}
	run.restarting = run.active
	f.mu.Unlock()

	_, err = f.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Interrupting message", Delivery: DeliveryInterrupt, WorkerOwner: f.owner}, Coordinator)

	if err == nil || !strings.Contains(err.Error(), "being restarted") {
		t.Fatalf("interrupt during a hand-over = %v", err)
	}
	if status := f.status(f.receipt.RequestID); status.Status != working {
		t.Fatalf("a refused interrupt stopped the request: %+v", status)
	}
}

func TestInterruptAfterACancelHasNothingLeftToInterrupt(t *testing.T) {
	t.Parallel()
	f := startInterruptFixture(t, "", StartInput{})

	// A cancel clears the queue and stops the request; the message that
	// follows starts when the stop is done, with nothing to interrupt.
	if _, err := f.Cancel(f.receipt.WorkerID, CancelOptions{NoWIP: true}); err != nil {
		t.Fatal(err)
	}
	receipt := f.submit("After the cancel", DeliveryInterrupt)
	if receipt.InterruptedRequestID != "" {
		t.Fatalf("a request that was canceled before is reported as interrupted: %+v", receipt)
	}
	f.run()
	if source := f.wait(f.receipt.RequestID).cancelSource(); source == nil || source.Action != cancelAction {
		t.Fatalf("the first request's cancel source = %+v", source)
	}
}

func TestInterruptedRequestGetsNoCheckAndNoReviewBothRunAfterTheNewRequest(t *testing.T) {
	t.Parallel()
	script := &checkScript{}
	f := startWithCheck(t, []string{"mvn -q test-compile"}, reviewerWith(0), script)
	f.edit("40")

	interrupting, err := f.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Take the other approach", Delivery: DeliveryInterrupt,
		Reviewer: reviewerWith(0), WorkerOwner: WorkerOwner{OwnerID: "owner", OwnerLabel: "Check project"}}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}

	interrupted := f.wait(f.receipt.RequestID)
	if interrupted.Status != canceled || interrupted.Check != nil || interrupted.Review != nil || interrupted.InterruptedBy != interrupting.RequestID {
		t.Fatalf("interrupted request = %+v", interrupted)
	}
	f.turn(f.writer)
	if commands := script.commands(); len(commands) != 0 {
		t.Fatalf("the interrupted request was checked: %v", commands)
	}
	f.noTurn(f.reviewer)

	f.edit("41")
	f.writer.reply <- "Done the other way."
	status := f.wait(interrupting.RequestID)
	if status.Check == nil || status.Check.Status != checkPassed {
		t.Fatalf("the new request's check = %+v", status.Check)
	}
	if commands := script.commands(); len(commands) != 1 {
		t.Fatalf("checks after the new request: %v", commands)
	}
	f.turn(f.reviewer)
}

// The stopped request's partial changes are reviewed with the new request,
// also when the new request changes nothing ("explain what you did").
func TestNewRequestThatChangesNothingStillGetsTheReviewOfThePartialChanges(t *testing.T) {
	t.Parallel()
	f := startWithCheck(t, nil, reviewerWith(0), &checkScript{})
	f.edit("40")

	interrupting, err := f.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Stop and explain what you did", Delivery: DeliveryInterrupt,
		Reviewer: reviewerWith(0), WorkerOwner: WorkerOwner{OwnerID: "owner", OwnerLabel: "Check project"}}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	f.wait(f.receipt.RequestID)
	f.turn(f.writer)
	f.noTurn(f.reviewer)

	f.writer.reply <- "I changed the answer file."
	f.wait(interrupting.RequestID)
	f.turn(f.reviewer)
}

func TestInterruptDuringACheckEndsTheCheckAndStartsTheMessage(t *testing.T) {
	t.Parallel()
	script := &checkScript{block: make(chan struct{}), entered: make(chan struct{}, 4)}
	f := startWithCheck(t, []string{"mvn -q test-compile"}, ReviewerOptions{}, script)
	f.edit("40")
	f.writer.reply <- "Done."
	select {
	case <-script.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the check did not start")
	}

	interrupting, err := f.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Stop checking, do this", Delivery: DeliveryInterrupt,
		WorkerOwner: WorkerOwner{OwnerID: "owner", OwnerLabel: "Check project"}}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}

	interrupted := f.wait(f.receipt.RequestID)
	if interrupted.Status != canceled || interrupted.InterruptedBy != interrupting.RequestID || interrupted.Reply != "Done." {
		t.Fatalf("interrupted request = %+v", interrupted)
	}
	if got := interrupted.cancelSource(); got == nil || got.Action != interruptAction {
		t.Fatalf("cancel source = %+v", got)
	}
	turn := f.turn(f.writer)
	if !strings.Contains(turn.Task, "Stop checking, do this") {
		t.Fatalf("the next turn was %q", turn.Task)
	}
}

func TestInterruptDuringACorrectionRoundStopsTheLoopAndStartsTheMessage(t *testing.T) {
	t.Parallel()
	f := startCorrectionFixture(t, 2)
	f.fix()
	round := f.Snapshot().Workers[0].LatestRequestID

	interrupting, err := f.Submit(SubmitInput{WorkerID: f.original.WorkerID, Task: "Do it differently", Delivery: DeliveryInterrupt,
		WorkerOwner: f.input.WorkerOwner}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}

	if interrupting.InterruptedRequestID != round {
		t.Fatalf("receipt = %+v, want the correction round %s interrupted", interrupting, round)
	}
	stopped := f.wait(round)
	if stopped.Status != canceled || stopped.InterruptedBy != interrupting.RequestID {
		t.Fatalf("correction round = %+v", stopped)
	}
	if turn := f.turn(f.writer); !strings.Contains(turn.Task, "Do it differently") {
		t.Fatalf("the next turn was %q", turn.Task)
	}
	root, err := f.Status(f.original.RequestID)
	if err != nil || root.Correction == nil || root.Correction.StopReason != "intervening request" {
		t.Fatalf("loop after the interrupt = %+v, %v", root.Correction, err)
	}
	f.writer.reply <- "Done differently."
	f.wait(interrupting.RequestID)
	if len(f.reviewer.started) != 0 {
		t.Fatal("the new request was reviewed without asking for it")
	}
}

func TestInterruptDuringACorrectionHoldStartsTheMessageAndEndsTheHold(t *testing.T) {
	t.Parallel()
	f, clock, verdict := startFollowUpCorrection(t)
	clock.delay(t)
	if verdict.Correction == nil || verdict.Correction.StartsAt.IsZero() {
		t.Fatalf("no hold: %+v", verdict.Correction)
	}

	interrupting, err := f.Submit(SubmitInput{WorkerID: f.original.WorkerID, Task: "Skip the hold", Delivery: DeliveryInterrupt,
		WorkerOwner: f.input.WorkerOwner}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}

	if interrupting.InterruptedRequestID != "" {
		t.Fatalf("an idle worker in a hold reports an interrupted request: %+v", interrupting)
	}
	if turn := f.turn(f.writer); !strings.Contains(turn.Task, "Skip the hold") {
		t.Fatalf("the next turn was %q", turn.Task)
	}
	status, err := f.Status(f.original.RequestID)
	if err != nil || status.Correction == nil || status.Correction.StopReason != "intervening request" {
		t.Fatalf("the hold after the message = %+v, %v", status.Correction, err)
	}
	clock.fire(t)
	f.requireNoWriterTurn()
}

func TestTheBackendsSayWhetherAStopKeepsTheirSession(t *testing.T) {
	t.Parallel()
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	backends := defaultBackends(service)
	for _, test := range []struct {
		runtime worker.Runtime
		role    worker.Role
		keeps   bool
	}{
		{worker.Codex, worker.Writing, true},
		{worker.Codex, worker.ReadOnly, true},
		{worker.ClaudeCode, worker.Writing, true},
		{worker.ClaudeCode, worker.ReadOnly, true},
		{worker.OpenCode, worker.Writing, true},
		{worker.OpenCode, worker.ReadOnly, true},
	} {
		backend, err := backends.Lookup(test.runtime)
		if err != nil {
			t.Fatal(err)
		}
		reporter, ok := backend.(worker.SessionAfterStop)
		if !ok {
			t.Fatalf("the %s backend does not say whether a stop keeps its session", test.runtime)
		}
		if reason := reporter.StopEndsSession(worker.Descriptor{Runtime: test.runtime, Role: test.role}); (reason == "") != test.keeps {
			t.Errorf("%s %s: stop ends the session = %q, keeps = %v", test.runtime, test.role, reason, test.keeps)
		}
	}
}
