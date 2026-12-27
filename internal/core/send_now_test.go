package core

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// nowBackend runs requests like interruptBackend and, unless unsupported is
// set, takes messages into the running turn: each one goes to steered.
type nowBackend struct {
	interruptBackend
	unsupported string
	steered     chan string
	// deliver replaces the default delivery, which passes text to steered.
	deliver func(ctx context.Context, text string) error
	// deliverMessage lets a test runtime confirm deliveries by identity.
	deliverMessage func(context.Context, worker.SteeringMessage) error
	// lateTurns makes the runtime one that may run a message arriving as its
	// turn ends as a turn of its own, as Claude Code, OpenCode and Copilot do.
	lateTurns bool
}

// SteeringStaysInTurn is worker.TurnBoundSteering: unless lateTurns says
// otherwise, the fixture runtime is like Codex.
func (b nowBackend) SteeringStaysInTurn() bool { return !b.lateTurns }

func (b nowBackend) Run(session worker.Session, req worker.Request) (worker.Session, string, error) {
	if b.unsupported != "" {
		req.Steering.Unsupported(b.unsupported)
	} else if b.deliverMessage != nil {
		detach := req.Steering.AttachMessage(b.deliverMessage)
		defer detach()
	} else {
		deliver := b.deliver
		if deliver == nil {
			deliver = func(_ context.Context, text string) error {
				b.steered <- text
				return nil
			}
		}
		detach := req.Steering.Attach(deliver)
		defer detach()
	}
	return b.interruptBackend.Run(session, req)
}

// startNowFixture starts a writer on a backend that takes messages into the
// running turn, or says why it cannot, and waits until the first request runs.
func startNowFixture(t *testing.T, unsupported string) (*interruptFixture, nowBackend) {
	t.Helper()
	return startNowFixtureWith(t, unsupported, nil)
}

// startNowFixtureWith is startNowFixture with the turn taking messages
// through deliver.
func startNowFixtureWith(t *testing.T, unsupported string, deliver func(context.Context, string) error) (*interruptFixture, nowBackend) {
	t.Helper()
	return startNowFixtureOn(t, unsupported, "", deliver)
}

// startNowFixtureOn is startNowFixtureWith on a runtime whose stop ends its
// session when ends says so.
func startNowFixtureOn(t *testing.T, unsupported, ends string, deliver func(context.Context, string) error) (*interruptFixture, nowBackend) {
	t.Helper()
	return startNowFixtureWithBackend(t, writing, nowBackend{
		interruptBackend: newInterruptBackend(t, ends),
		unsupported:      unsupported, steered: make(chan string, 8), deliver: deliver,
	})
}

func startNowFixtureWithBackend(t *testing.T, role string, backend nowBackend) (*interruptFixture, nowBackend) {
	t.Helper()
	owner := WorkerOwner{OwnerID: "owner", OwnerLabel: "Send now project"}
	return startNowFixtureForOwner(t, role, backend, owner)
}

func startNowFixtureForOwner(t *testing.T, role string, backend nowBackend, owner WorkerOwner) (*interruptFixture, nowBackend) {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	service, err := NewService(ctx, t.TempDir(), "", "")
	if err != nil {
		stop()
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(); service.WaitForShutdown() })
	service.backends.Register(worker.Codex, backend)
	f := &interruptFixture{T: t, Service: service, backend: backend.interruptBackend, owner: owner}
	input := StartInput{Repository: initStartupTestRepository(t), Role: role, WorkerOwner: f.owner, Task: "First task"}
	if f.receipt, err = service.Start(input); err != nil {
		t.Fatal(err)
	}
	f.checkout = f.run().request.Checkout
	return f, backend
}

func (f *interruptFixture) submitNow(task, submissionID string) (Receipt, error) {
	f.Helper()
	return f.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: task, Delivery: DeliveryNow, SubmissionID: submissionID, WorkerOwner: f.owner}, Coordinator)
}

func TestSendNowGoesIntoTheRunningTurnAsAStepOfTheRequest(t *testing.T) {
	t.Parallel()
	f, backend := startNowFixture(t, "")
	waiting := f.submit("Queued message", "")

	receipt, err := f.submitNow("Use the second approach.", "now-1")
	if err != nil {
		t.Fatal(err)
	}

	if receipt.RequestID != f.receipt.RequestID || !receipt.SentIntoRunningRequest || receipt.WorkerID != f.receipt.WorkerID {
		t.Fatalf("receipt = %+v, want the running request %s", receipt, f.receipt.RequestID)
	}
	select {
	case text := <-backend.steered:
		if text != "Use the second approach." {
			t.Fatalf("the turn got %q", text)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the message did not reach the running turn")
	}
	running := f.status(f.receipt.RequestID)
	if running.Status != working || len(running.SentNow) != 1 || running.SentNow[0].Text != "Use the second approach." || running.SentNow[0].Sender != Coordinator {
		t.Fatalf("running request = %+v", running)
	}
	if !slices.ContainsFunc(running.ToolGroups, func(group ToolGroup) bool {
		return group.Kind == sentNowKind && group.Call == "Use the second approach."
	}) {
		t.Fatalf("steps = %+v, want the message as a step", running.ToolGroups)
	}
	if ids := f.Snapshot().Workers[0].RequestIDs; len(ids) != 2 {
		t.Fatalf("request IDs = %q, want no request for the message", ids)
	}
	if status := f.status(waiting.RequestID); status.Status != queued {
		t.Fatalf("queued message = %q, want it still queued", status.Status)
	}

	// A retry with the same submission ID returns the receipt and sends nothing.
	again, err := f.submitNow("Use the second approach.", "now-1")
	if err != nil || !reflect.DeepEqual(again, receipt) {
		t.Fatalf("retry = %+v, %v; want %+v", again, err, receipt)
	}
	select {
	case text := <-backend.steered:
		t.Fatalf("the retry sent %q again", text)
	case <-time.After(200 * time.Millisecond):
	}

	f.backend.replies <- "Done with the second approach"
	if done := f.wait(f.receipt.RequestID); done.Status != completed {
		t.Fatalf("request = %+v", done)
	}
	f.mu.Lock()
	run, _ := f.workerLocked(f.receipt.WorkerID)
	task, later := f.reviewTaskLocked(run.worker, f.requests[f.receipt.RequestID].request)
	f.mu.Unlock()
	history := f.conversationBefore(run, 3)
	if !strings.Contains(history, "Use the second approach.") {
		t.Fatalf("conversation excerpts = %q, want the message sent now", history)
	}
	if !later || !strings.Contains(task, "First task") || !strings.Contains(task, "Use the second approach.") {
		t.Fatalf("review task = %q, want the task and the message sent now", task)
	}
}

func TestSendNowRefusesWhatCannotGoIntoTheRunningTurn(t *testing.T) {
	t.Parallel()
	t.Run("runtime cannot", func(t *testing.T) {
		f, _ := startNowFixture(t, "this session reads its task as plain text")
		_, err := f.submitNow("Now please.", "")
		if !errors.Is(err, ErrSendNowRefused) || !strings.Contains(err.Error(), "cannot take a message mid-turn") ||
			!strings.Contains(err.Error(), "interrupt") || !strings.Contains(err.Error(), "queue") {
			t.Fatalf("send now = %v, want the refusal with interrupt and queue", err)
		}
		if ids := f.Snapshot().Workers[0].RequestIDs; len(ids) != 1 {
			t.Fatalf("a refused message was recorded: %q", ids)
		}
		if reason := f.Snapshot().Workers[0].SendNowUnavailable; !strings.Contains(reason, "plain text") {
			t.Fatalf("worker says send now is available: %q", reason)
		}
	})

	t.Run("worker of another conversation", func(t *testing.T) {
		f, backend := startNowFixture(t, "")
		_, err := f.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Now please.", Delivery: DeliveryNow,
			WorkerOwner: WorkerOwner{OwnerID: "other", OwnerLabel: "Other"}}, Coordinator)
		if !errors.Is(err, ErrSendNowRefused) || !strings.Contains(err.Error(), "another conversation") {
			t.Fatalf("send now = %v", err)
		}
		if len(backend.steered) != 0 {
			t.Fatal("a refused message reached the turn")
		}
	})

	t.Run("cancel under way", func(t *testing.T) {
		f, _ := startNowFixture(t, "")
		f.submit("Interrupting message", DeliveryInterrupt)
		_, err := f.submitNow("Now please.", "")
		if !errors.Is(err, ErrSendNowRefused) || !strings.Contains(err.Error(), "being stopped") {
			t.Fatalf("send now = %v", err)
		}
	})

	t.Run("turn ended", func(t *testing.T) {
		f, _ := startNowFixture(t, "")
		f.mu.Lock()
		run, _ := f.workerLocked(f.receipt.WorkerID)
		run.active.steering = &worker.Steering{}
		f.mu.Unlock()
		_, err := f.submitNow("Now please.", "")
		if !errors.Is(err, ErrSendNowRefused) || !strings.Contains(err.Error(), "no turn") {
			t.Fatalf("send now = %v", err)
		}
		if status := f.status(f.receipt.RequestID); len(status.SentNow) != 0 {
			t.Fatalf("a refused message was recorded: %+v", status.SentNow)
		}
	})
}

func TestSendNowToAnIdleWorkerIsANormalSubmit(t *testing.T) {
	t.Parallel()
	f, _ := startNowFixture(t, "")
	f.backend.replies <- "First reply"
	f.wait(f.receipt.RequestID)

	receipt, err := f.submitNow("Next task", "")
	if err != nil {
		t.Fatal(err)
	}
	if receipt.RequestID == f.receipt.RequestID || receipt.SentIntoRunningRequest {
		t.Fatalf("receipt = %+v, want a new request", receipt)
	}
	if run := f.run(); !strings.Contains(run.request.Task, "Next task") {
		t.Fatalf("the worker ran %q", run.request.Task)
	}
}

// gatedDelivery takes messages into the turn only when the test releases
// them: started reports each message as the runtime starts taking it.
type gatedDelivery struct {
	started chan string
	release chan error
}

func newGatedDelivery() gatedDelivery {
	return gatedDelivery{started: make(chan string, 8), release: make(chan error, 8)}
}

func (g gatedDelivery) deliver(ctx context.Context, text string) error {
	g.started <- text
	select {
	case err := <-g.release:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g gatedDelivery) awaitStart(t *testing.T) {
	t.Helper()
	select {
	case <-g.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the message did not reach the runtime")
	}
}

// A turn that ends while the runtime takes a message waits for it: the
// request finishes with the message recorded, and its review task has it.
func TestSendNowIsRecordedBeforeTheTurnEndsThatTookIt(t *testing.T) {
	t.Parallel()
	gate := newGatedDelivery()
	f, _ := startNowFixtureWith(t, "", gate.deliver)
	sent := make(chan error, 1)
	go func() {
		_, err := f.submitNow("Also name the second approach.", "")
		sent <- err
	}()
	gate.awaitStart(t)

	f.backend.replies <- "Done"
	select {
	case <-f.requests[f.receipt.RequestID].done:
		t.Fatal("the request finished while its turn took a message")
	case <-time.After(300 * time.Millisecond):
	}
	gate.release <- nil
	if err := <-sent; err != nil {
		t.Fatal(err)
	}

	done := f.wait(f.receipt.RequestID)
	if done.Status != completed || len(done.SentNow) != 1 {
		t.Fatalf("request = %+v, want it completed with the message", done.Request)
	}
	f.mu.Lock()
	run, _ := f.workerLocked(f.receipt.WorkerID)
	task, _ := f.reviewTaskLocked(run.worker, f.requests[f.receipt.RequestID].request)
	f.mu.Unlock()
	if !strings.Contains(task, "Also name the second approach.") {
		t.Fatalf("review task = %q", task)
	}
}

// Two messages sent now at once reach the turn one after the other and are
// recorded in that order.
func TestSendNowRecordsMessagesInTheOrderTheRuntimeTookThem(t *testing.T) {
	t.Parallel()
	gate := newGatedDelivery()
	f, _ := startNowFixtureWith(t, "", gate.deliver)
	sent := make(chan error, 2)
	go func() { _, err := f.submitNow("First message.", ""); sent <- err }()
	gate.awaitStart(t)
	go func() { _, err := f.submitNow("Second message.", ""); sent <- err }()
	select {
	case text := <-gate.started:
		t.Fatalf("%q reached the runtime while it took the first message", text)
	case <-time.After(200 * time.Millisecond):
	}

	gate.release <- nil
	gate.awaitStart(t)
	gate.release <- nil
	for range 2 {
		if err := <-sent; err != nil {
			t.Fatal(err)
		}
	}
	status := f.status(f.receipt.RequestID)
	if len(status.SentNow) != 2 || status.SentNow[0].Text != "First message." || status.SentNow[1].Text != "Second message." {
		t.Fatalf("sent_now = %+v", status.SentNow)
	}
}

func TestSendNowFailedSaveKeepsTheConfirmationWithoutTakingOwnership(t *testing.T) {
	t.Parallel()
	f, _ := startNowFixtureForOwner(t, readOnly, nowBackend{
		interruptBackend: newInterruptBackend(t, ""),
		steered:          make(chan string, 1),
	}, WorkerOwner{})
	f.owner = WorkerOwner{OwnerID: "sender"}
	f.mu.Lock()
	restore := blockStateWrites(&f.requestState)
	f.mu.Unlock()
	receipt, err := f.submitNow("Change direction", "now")
	f.mu.Lock()
	restore()
	f.mu.Unlock()
	if err != nil || !receipt.SentIntoRunningRequest {
		t.Fatalf("send now = %+v, %v", receipt, err)
	}
	if owner := f.Snapshot().Workers[0].OwnerID; owner != "" {
		t.Errorf("failed save gave the worker to %q", owner)
	}
	if got := f.status(receipt.RequestID).SentNow; len(got) != 1 || got[0].Text != "Change direction" {
		t.Fatalf("confirmed messages = %+v", got)
	}
}

func TestSendNowRefusesAWaitingConversationAfterTheWorkerGetsAnOwner(t *testing.T) {
	t.Parallel()
	gate := newGatedDelivery()
	f, _ := startNowFixtureForOwner(t, "", nowBackend{
		interruptBackend: newInterruptBackend(t, ""),
		deliver:          gate.deliver,
	}, WorkerOwner{})

	send := func(ownerID string) error {
		_, err := f.Submit(SubmitInput{
			WorkerID: f.receipt.WorkerID, Task: "Message from " + ownerID, Delivery: DeliveryNow,
			SubmissionID: ownerID, WorkerOwner: WorkerOwner{OwnerID: ownerID},
		}, Coordinator)
		return err
	}
	first := make(chan error, 1)
	go func() { first <- send("first") }()
	gate.awaitStart(t)

	second := make(chan error, 1)
	go func() { second <- send("second") }()
	deadline := time.After(5 * time.Second)
	poll := time.NewTicker(time.Millisecond)
	defer poll.Stop()
	for {
		f.mu.Lock()
		waiting := f.sendingNow["second"]
		f.mu.Unlock()
		if waiting {
			break
		}
		select {
		case <-poll.C:
		case <-deadline:
			t.Fatal("the second conversation did not wait for the first")
		}
	}

	gate.release <- nil
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if owner := f.Snapshot().Workers[0].OwnerID; owner != "first" {
		t.Fatalf("worker owner = %q, want first", owner)
	}
	select {
	case err := <-second:
		if !errors.Is(err, ErrSendNowRefused) || !strings.Contains(err.Error(), "worker belongs to another conversation") {
			t.Fatalf("second send now = %v, want the ownership refusal", err)
		}
	case text := <-gate.started:
		t.Fatalf("the second conversation reached the runtime with %q", text)
	case <-deadline:
		t.Fatal("the second conversation did not get a refusal")
	}
}

// A runtime that does not answer in time leaves the outcome unknown: the
// caller is told to check before sending again, and nothing is recorded.
func TestSendNowTimeoutReportsAnUnknownOutcome(t *testing.T) {
	previous := sendNowTimeout
	sendNowTimeout = 200 * time.Millisecond
	t.Cleanup(func() { sendNowTimeout = previous })
	gate := newGatedDelivery()
	f, _ := startNowFixtureWith(t, "", gate.deliver)

	_, err := f.submitNow("Now please.", "")
	if !errors.Is(err, ErrSendNowUnknown) || errors.Is(err, ErrSendNowRefused) || !strings.Contains(err.Error(), "request_status") {
		t.Fatalf("send now = %v, want an unknown outcome that names request_status", err)
	}
	if status := f.status(f.receipt.RequestID); len(status.SentNow) != 0 {
		t.Fatalf("an unconfirmed message was recorded: %+v", status.SentNow)
	}
}

// An interrupt waits for no message sent now: while one is being handed to
// the turn it is refused, and afterwards the interrupting request carries
// the messages the stopped turn may not have read.
func TestInterruptAfterSendNowCarriesItsMessages(t *testing.T) {
	t.Parallel()
	gate := newGatedDelivery()
	f, _ := startNowFixtureWith(t, "", gate.deliver)
	sent := make(chan error, 1)
	go func() { _, err := f.submitNow("Use the second approach.", ""); sent <- err }()
	gate.awaitStart(t)

	_, err := f.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Stop and do this.", Delivery: DeliveryInterrupt, WorkerOwner: f.owner}, Coordinator)
	if !errors.Is(err, ErrInterruptRefused) || !strings.Contains(err.Error(), "sent now") {
		t.Fatalf("interrupt during send now = %v", err)
	}
	gate.release <- nil
	if err := <-sent; err != nil {
		t.Fatal(err)
	}

	interrupting := f.submit("Stop and do this.", DeliveryInterrupt)
	f.wait(f.receipt.RequestID)
	next := f.run()
	if interrupting.InterruptedRequestID != f.receipt.RequestID || !strings.Contains(next.request.Task, "Stop and do this.") ||
		!strings.Contains(next.request.Task, "Use the second approach.") || !strings.Contains(next.request.Task, "may not have read") {
		t.Fatalf("interrupting request got %q", next.request.Task)
	}
}

// A retry of a failed request runs its task again with the messages sent
// into it, and the review does not take the repeated task for a later
// instruction.
func TestRetryOfAFailedRequestCarriesItsMessagesSentNow(t *testing.T) {
	t.Parallel()
	f, backend := startNowFixture(t, "")
	if _, err := f.submitNow("Use the second approach.", ""); err != nil {
		t.Fatal(err)
	}
	<-backend.steered
	f.backend.failures <- errors.New("the model failed")
	if failedStatus := f.wait(f.receipt.RequestID); failedStatus.Status != failed {
		t.Fatalf("request = %+v", failedStatus.Request)
	}

	retry, err := f.RetryFailedRequest(f.receipt.WorkerID)
	if err != nil {
		t.Fatal(err)
	}
	rerun := f.run()
	if !strings.Contains(rerun.request.Task, "First task") || !strings.Contains(rerun.request.Task, "Use the second approach.") {
		t.Fatalf("retry got %q", rerun.request.Task)
	}
	f.backend.replies <- "Done"
	f.wait(retry.RequestID)

	f.mu.Lock()
	run, _ := f.workerLocked(f.receipt.WorkerID)
	task, _ := f.reviewTaskLocked(run.worker, f.requests[retry.RequestID].request)
	f.mu.Unlock()
	if strings.Count(task, "First task") != 1 || !strings.Contains(task, "Use the second approach.") {
		t.Fatalf("review task = %q, want the task once and the message", task)
	}
}

// A restart on another model gives the new worker the messages sent into
// the canceled run.
func TestRestartCarriesTheMessagesSentNow(t *testing.T) {
	t.Parallel()
	f, backend := startNowFixture(t, "")
	for _, text := range []string{"First message.", "Second message."} {
		if _, err := f.submitNow(text, ""); err != nil {
			t.Fatal(err)
		}
		<-backend.steered
	}

	start, err := f.restartStart(RestartInput{RequestID: f.receipt.RequestID, Model: "other"}, restarter{actor: User})
	if err != nil {
		t.Fatal(err)
	}
	first, second := strings.Index(start.Task, "First message."), strings.Index(start.Task, "Second message.")
	if !strings.HasPrefix(start.Task, "First task") || first < 0 || second < first {
		t.Fatalf("restarted task = %q, want the task and both messages in order", start.Task)
	}
}

// supportBackend knows before its Run starts that its sessions cannot take a
// message mid-turn.
type supportBackend struct {
	nowBackend
	reason string
}

func (b supportBackend) SendNowUnavailable(worker.Session, worker.Descriptor) string { return b.reason }

// A backend that knows before the turn that it cannot take a message says
// so from the start of the request: the worker shows it and the refusal
// names the reason.
func TestSendNowIsUnavailableFromTheStartOfTheRequest(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithCancel(t.Context())
	service, err := NewService(ctx, t.TempDir(), "", "")
	if err != nil {
		stop()
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(); service.WaitForShutdown() })
	inner := nowBackend{interruptBackend: newInterruptBackend(t, ""), steered: make(chan string, 8)}
	service.backends.Register(worker.Codex, supportBackend{nowBackend: inner, reason: "this version cannot"})
	f := &interruptFixture{T: t, Service: service, backend: inner.interruptBackend, owner: WorkerOwner{OwnerID: "owner", OwnerLabel: "Send now project"}}
	if f.receipt, err = service.Start(StartInput{Repository: initStartupTestRepository(t), Role: writing, WorkerOwner: f.owner, Task: "First task"}); err != nil {
		t.Fatal(err)
	}
	f.run()

	if reason := f.Snapshot().Workers[0].SendNowUnavailable; reason != "this version cannot" {
		t.Fatalf("send_now_unavailable = %q", reason)
	}
	if _, err := f.submitNow("Now please.", ""); !errors.Is(err, ErrSendNowRefused) || !strings.Contains(err.Error(), "this version cannot") {
		t.Fatalf("send now = %v, want the runtime's reason", err)
	}
}

// A runtime that can neither take a message mid-turn nor keep its session
// after a stop (OpenCode 2.4) is offered only the queue: the refusal and the
// worker name no interrupt.
func TestSendNowRefusalNamesOnlyTheAlternativesThatWork(t *testing.T) {
	t.Parallel()
	const ends = "this runtime ends its session when a turn is stopped"
	f, _ := startNowFixtureOn(t, "this version cannot", ends, nil)

	_, err := f.submitNow("Now please.", "")

	if !errors.Is(err, ErrSendNowRefused) || strings.Contains(err.Error(), "interrupt") || !strings.Contains(err.Error(), "queue") {
		t.Fatalf("send now = %v, want a refusal that names only the queue", err)
	}
	if reason := f.Snapshot().Workers[0].InterruptUnavailable; reason != ends {
		t.Fatalf("interrupt_unavailable = %q, want the runtime's reason", reason)
	}
}

// A worker whose runtime keeps its session after a stop says nothing about
// interrupt.
func TestWorkerThatTakesAnInterruptSaysNothingAboutIt(t *testing.T) {
	t.Parallel()
	f, _ := startNowFixture(t, "")
	if reason := f.Snapshot().Workers[0].InterruptUnavailable; reason != "" {
		t.Fatalf("interrupt_unavailable = %q", reason)
	}
}

// A runtime that handed the message over but got no confirmation from the
// turn leaves the outcome unknown at once, without waiting for the timeout,
// and nothing is recorded.
func TestSendNowWithoutTheRuntimesConfirmationReportsAnUnknownOutcome(t *testing.T) {
	t.Parallel()
	f, _ := startNowFixtureWith(t, "", func(context.Context, string) error {
		return fmt.Errorf("%w: the runtime ended before it echoed the message", worker.ErrDeliveryUnconfirmed)
	})

	_, err := f.submitNow("Now please.", "")

	if !errors.Is(err, ErrSendNowUnknown) || errors.Is(err, ErrSendNowRefused) || !strings.Contains(err.Error(), "echoed") {
		t.Fatalf("send now = %v, want an unknown outcome with the runtime's reason", err)
	}
	if status := f.status(f.receipt.RequestID); len(status.SentNow) != 0 {
		t.Fatalf("an unconfirmed message was recorded: %+v", status.SentNow)
	}
}

// interruptAfterSendNow sends "Old message." into the first request, then
// interrupts it with "Stop and do this.", and returns the interrupting
// request once it runs.
func interruptAfterSendNow(t *testing.T) (*interruptFixture, nowBackend, Receipt) {
	t.Helper()
	f, backend := startNowFixture(t, "")
	if _, err := f.submitNow("Old message.", ""); err != nil {
		t.Fatal(err)
	}
	<-backend.steered
	interrupting := f.submit("Stop and do this.", DeliveryInterrupt)
	f.wait(f.receipt.RequestID)
	f.run()
	return f, backend, interrupting
}

// assertCarriedBefore checks that task gives the messages sent into the
// stopped request as earlier than the task, never as later instructions,
// and the messages sent into the repeated run, if any, as later ones.
func assertCarriedBefore(t *testing.T, task, later string) {
	t.Helper()
	old := strings.Index(task, "Old message.")
	if old < 0 || !strings.Contains(task[:old], "before this task") {
		t.Fatalf("task = %q, want the stopped request's message as one that came before", task)
	}
	if heading := strings.Index(task, "later instructions"); heading >= 0 && heading < old {
		t.Fatalf("task = %q, gives the stopped request's message as a later instruction", task)
	}
	if strings.Contains(task, "earlier run of this task") && later == "" {
		t.Fatalf("task = %q, says the stopped request's message went into this task", task)
	}
	if later != "" {
		newer, heading := strings.Index(task, later), strings.Index(task, "later instructions")
		if newer < 0 || heading < 0 || heading > newer {
			t.Fatalf("task = %q, want %q as a later instruction", task, later)
		}
	}
}

// A retry of a request that interrupted another gives the messages sent into
// the stopped request as earlier than its task, and those sent into the
// failed run as later instructions.
func TestRetryOfAnInterruptingRequestKeepsTheStoppedRequestsMessagesBeforeIt(t *testing.T) {
	t.Parallel()
	f, backend, interrupting := interruptAfterSendNow(t)
	if _, err := f.submitNow("Newer message.", ""); err != nil {
		t.Fatal(err)
	}
	<-backend.steered
	f.backend.failures <- errors.New("the model failed")
	f.wait(interrupting.RequestID)

	if _, err := f.RetryFailedRequest(f.receipt.WorkerID); err != nil {
		t.Fatal(err)
	}

	rerun := f.run()
	if !strings.Contains(rerun.request.Task, "Stop and do this.") {
		t.Fatalf("retry got %q", rerun.request.Task)
	}
	assertCarriedBefore(t, rerun.request.Task, "Newer message.")
}

// A restart of a request that interrupted another gives the messages sent
// into the stopped request as earlier than its task, not as messages sent
// into the restarted run.
func TestRestartOfAnInterruptingRequestKeepsTheStoppedRequestsMessagesBeforeIt(t *testing.T) {
	t.Parallel()
	f, _, interrupting := interruptAfterSendNow(t)

	start, err := f.restartStart(RestartInput{RequestID: interrupting.RequestID, Model: "other"}, restarter{actor: User})
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(start.Task, "Stop and do this.") {
		t.Fatalf("restarted task = %q", start.Task)
	}
	assertCarriedBefore(t, start.Task, "")
}

// The review of a queued request sees a message that interrupted the request
// before it and ran first: it changed the worktree before the queued one.
func TestReviewOfAQueuedRequestSeesTheMessageThatRanAheadOfIt(t *testing.T) {
	t.Parallel()
	f := startInterruptFixture(t, "", StartInput{})
	queued := f.submit("Queued message", "")
	interrupting := f.submit("Interrupting message", DeliveryInterrupt)
	f.run()
	f.backend.replies <- "Interrupting reply"
	f.wait(interrupting.RequestID)
	f.run()
	f.backend.replies <- "Queued reply"
	f.wait(queued.RequestID)

	f.mu.Lock()
	run, _ := f.workerLocked(f.receipt.WorkerID)
	task, _ := f.reviewTaskLocked(run.worker, f.requests[queued.RequestID].request)
	f.mu.Unlock()

	first, ahead, last := strings.Index(task, "First task"), strings.Index(task, "Interrupting message"), strings.Index(task, "Queued message")
	if first < 0 || ahead < first || last < ahead {
		t.Fatalf("review task = %q, want the tasks in the order they ran", task)
	}
}
