package core

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestWorkerAccessByCallerAndAction(t *testing.T) {
	const (
		ownerID = "owner-conversation-id"
		otherID = "other-conversation-id"

		userOwned      = "user on owned worker"
		userUnowned    = "user on unowned worker"
		sessionOwned   = "private session on owned worker record"
		sessionUnowned = "private session on unowned worker"
		owner          = "owning conversation"
		foreign        = "other conversation"
		knownUnowned   = "identified caller on unowned worker"
		unknownOwned   = "unidentified caller on owned worker"
		unknownUnowned = "unidentified caller on unowned worker"
	)
	callers := []struct {
		name, workerOwner, callerID string
		sender                      Sender
		private                     bool
	}{
		{name: userOwned, workerOwner: ownerID, sender: User},
		{name: userUnowned, sender: User},
		{name: sessionOwned, workerOwner: ownerID, sender: Coordinator, private: true},
		{name: sessionUnowned, sender: Coordinator, private: true},
		{name: owner, workerOwner: ownerID, callerID: ownerID, sender: Coordinator},
		{name: foreign, workerOwner: ownerID, callerID: otherID, sender: Coordinator},
		{name: knownUnowned, callerID: otherID, sender: Coordinator},
		{name: unknownOwned, workerOwner: ownerID, sender: Coordinator},
		{name: unknownUnowned, sender: Coordinator},
	}
	type outcome struct {
		kind error
		text string
	}
	claimIdentity := outcome{text: "claim requires a conversation identity"}
	noOwningConversation := outcome{ErrWorkerCloseRefused, "worker close refused: worker has no owning conversation"}
	interruptHint := outcome{ErrInterruptRefused, "interrupt refused: worker belongs to a conversation; interrupt it from that conversation or in the TUI"}
	sendNowHint := outcome{ErrSendNowRefused, "send now refused: worker belongs to a conversation; send to it from that conversation or in the TUI"}
	waitDeadline := outcome{context.DeadlineExceeded, "context deadline exceeded"}
	// Omit the model to test admission without starting a replacement worker.
	restartNeedsModel := outcome{ErrRestartRefused, "restart refused: name a model, an effort or a runtime for the new worker"}
	for _, action := range []struct {
		name        string
		idle        bool
		invoke      func(workerAccessFixture) error
		defaultWant outcome
		want        map[string]outcome
	}{
		{name: "cancel", invoke: workerAccessFixture.cancel, want: map[string]outcome{
			foreign:      {ErrWorkerCancelRefused, "worker cancel refused: worker belongs to another conversation"},
			unknownOwned: {ErrWorkerCancelRefused, "worker cancel refused: worker belongs to a conversation; cancel it from that conversation or in the TUI"},
		}},
		{name: "restart", invoke: workerAccessFixture.restart, defaultWant: restartNeedsModel, want: map[string]outcome{
			foreign:      {ErrRestartRefused, "restart refused: worker belongs to another conversation"},
			unknownOwned: {ErrRestartRefused, "restart refused: worker belongs to a conversation; restart it from that conversation or in the TUI"},
		}},
		{name: "dismiss", invoke: workerAccessFixture.dismiss, want: map[string]outcome{
			foreign:      {ErrFindingDismissRefused, "finding dismissal refused: worker belongs to another conversation"},
			unknownOwned: {ErrFindingDismissRefused, "finding dismissal refused: worker belongs to a conversation; dismiss the finding from that conversation or in the TUI"},
		}},
		{name: "answer", invoke: workerAccessFixture.answer, want: map[string]outcome{
			foreign:      {ErrQuestionAnswerRefused, "worker question answer refused: worker belongs to another conversation"},
			unknownOwned: {ErrQuestionAnswerRefused, "worker question answer refused: answer it from its conversation or in the TUI"},
		}},
		{name: "interrupt", invoke: submitForWorkerAccess(DeliveryInterrupt), want: map[string]outcome{
			foreign:      {ErrInterruptRefused, "interrupt refused: worker belongs to another conversation"},
			unknownOwned: interruptHint, sessionOwned: interruptHint,
		}},
		{name: "send now", invoke: submitForWorkerAccess(DeliveryNow), want: map[string]outcome{
			foreign:      {ErrSendNowRefused, "send now refused: worker belongs to another conversation"},
			unknownOwned: sendNowHint, sessionOwned: sendNowHint,
		}},
		{name: "interrupt when idle", idle: true, invoke: submitForWorkerAccess(DeliveryInterrupt)},
		{name: "send now when idle", idle: true, invoke: submitForWorkerAccess(DeliveryNow)},
		{name: "close", idle: true, invoke: workerAccessFixture.close, want: map[string]outcome{
			foreign:      {ErrWorkerCloseRefused, "worker close refused: worker belongs to another conversation"},
			unknownOwned: {ErrWorkerCloseRefused, "worker close refused: close requires a conversation identity"},
			knownUnowned: noOwningConversation, unknownUnowned: noOwningConversation,
		}},
		{name: "claim", idle: true, invoke: workerAccessFixture.claim, want: map[string]outcome{
			foreign:      {text: "worker already belongs to another conversation"},
			unknownOwned: claimIdentity, unknownUnowned: claimIdentity,
		}},
		{name: "wait for a pending question", invoke: workerAccessFixture.wait, want: map[string]outcome{
			userOwned: waitDeadline, userUnowned: waitDeadline, foreign: waitDeadline, unknownOwned: waitDeadline,
		}},
		{name: "wait for a finished request", idle: true, invoke: workerAccessFixture.wait},
	} {
		t.Run(action.name, func(t *testing.T) {
			for _, caller := range callers {
				// Claim is only an entry point on the coordinator socket.
				if action.name == "claim" && (caller.sender == User || caller.private) {
					continue
				}
				t.Run(caller.name, func(t *testing.T) {
					f := newWorkerAccessFixture(t, caller.workerOwner, action.idle)
					f.caller = WorkerOwner{OwnerID: caller.callerID, OwnerLabel: "Caller"}
					f.sender, f.private = caller.sender, caller.private
					err := action.invoke(f)
					want, listed := action.want[caller.name]
					if !listed {
						want = action.defaultWant
					}
					switch {
					case want.text == "":
						if err != nil {
							t.Fatalf("got %v, want success", err)
						}
					case err == nil || err.Error() != want.text:
						t.Fatalf("got %v, want %q", err, want.text)
					case want.kind != nil:
						if !errors.Is(err, want.kind) {
							t.Fatalf("got error %T, want an error matching %v", err, want.kind)
						}
					case reflect.TypeOf(err) != reflect.TypeOf(errors.New("")):
						t.Fatalf("got error %T, want a plain error", err)
					}
				})
			}
		})
	}
}

type workerAccessFixture struct {
	*testing.T
	*Service
	run     *workerRun
	request *requestRun
	caller  WorkerOwner
	sender  Sender
	private bool
}

func newWorkerAccessFixture(t *testing.T, ownerID string, idle bool) workerAccessFixture {
	t.Helper()
	service, run, request := questionService(t, WorkerOwner{OwnerID: ownerID, OwnerLabel: "Owner"})
	run.worker.LatestRequestID = request.request.RequestID
	run.worker.Status = working
	// Exercise admission and persistence without a request loop or runtime process.
	run.stopped = make(chan struct{})
	close(run.stopped)
	service.backends = worker.NewRegistry()
	service.backends.Register(worker.Codex, interruptBackend{})
	request.steering = &worker.Steering{}
	t.Cleanup(request.steering.Attach(func(context.Context, string) error { return nil }))
	if idle {
		run.worker.Status, request.request.Status = ready, completed
		run.active = nil
		close(request.done)
	}
	return workerAccessFixture{T: t, Service: service, run: run, request: request}
}

func (f workerAccessFixture) cancel() error {
	options := CancelOptions{NoWIP: true}
	id := f.run.worker.ID
	var err error
	switch {
	case f.sender == User:
		_, err = f.Cancel(id, options)
	case f.private:
		_, err = f.CancelSessionWorker(id, options)
	default:
		_, err = f.CancelOwnedWorker(id, f.caller, options)
	}
	return err
}

func (f workerAccessFixture) restart() error {
	input := RestartInput{RequestID: f.request.request.RequestID}
	var err error
	switch {
	case f.sender == User:
		_, err = f.RestartRequest(f.Context(), input)
	case f.private:
		_, err = f.RestartSessionRequest(f.Context(), input)
	default:
		_, err = f.RestartOwnedRequest(f.Context(), input, f.caller)
	}
	return err
}

func (f workerAccessFixture) dismiss() error {
	id := f.request.request.RequestID
	f.request.request.Review = &Review{WriterRequestID: id, Findings: []ReviewFinding{{ID: "finding"}}}
	input := DismissFindingInput{RequestID: id, FindingID: "finding", Reason: "Already addressed."}
	var err error
	switch {
	case f.sender == User:
		_, err = f.DismissFinding(input)
	case f.private:
		_, err = f.DismissSessionFinding(input, f.caller.OwnerLabel)
	default:
		_, err = f.DismissOwnedFinding(input, f.caller)
	}
	return err
}

func (f workerAccessFixture) askQuestion() string {
	f.conversationViews = map[string]int{f.run.worker.ID: 1}
	f.questionObserver(f.run, f.request).Pending("server", []worker.QuestionPrompt{{ID: "format", Question: "Which format?"}},
		func(worker.QuestionAnswers) error { return nil }, nil)
	return f.request.request.Questions[0].ID
}

func (f workerAccessFixture) answer() error {
	id := f.askQuestion()
	answers := worker.QuestionAnswers{"format": {"Plain text"}}
	input := AnswerQuestionInput{RequestID: f.request.request.RequestID, QuestionID: id, Answers: answers}
	switch {
	case f.sender == User:
		return f.AnswerQuestion(id, answers)
	case f.private:
		return f.AnswerSessionQuestion(input, f.caller.OwnerLabel)
	default:
		return f.AnswerOwnedQuestion(input, f.caller)
	}
}

func submitForWorkerAccess(mode DeliveryMode) func(workerAccessFixture) error {
	return func(f workerAccessFixture) error {
		idle := f.run.active == nil
		receipt, err := f.Submit(SubmitInput{WorkerID: f.run.worker.ID, Task: "Second message", WorkerOwner: f.caller, Delivery: mode}, f.sender)
		if err != nil {
			return err
		}
		interrupted := receipt.InterruptedRequestID == f.request.request.RequestID
		if interrupted != (!idle && mode == DeliveryInterrupt) || receipt.SentIntoRunningRequest != (!idle && mode == DeliveryNow) {
			f.Fatalf("unexpected %s delivery receipt: %+v", mode, receipt)
		}
		return nil
	}
}

func (f workerAccessFixture) close() error {
	id := f.run.worker.ID
	switch {
	case f.sender == User:
		return f.CloseWorker(f.Context(), id)
	case f.private:
		return f.CloseSessionWorker(f.Context(), id)
	default:
		return f.CloseOwnedWorker(f.Context(), id, f.caller.OwnerID)
	}
}

func (f workerAccessFixture) claim() error {
	_, err := f.ClaimWorker(f.run.worker.ID, f.caller)
	return err
}

func (f workerAccessFixture) wait() error {
	finished := f.request.request.finished()
	if !finished {
		f.askQuestion()
	}
	ctx, cancel := context.WithTimeout(f.Context(), 100*time.Millisecond)
	defer cancel()
	id := f.request.request.RequestID
	var status RequestStatus
	var err error
	if f.sender == User {
		status, err = f.WaitStatus(ctx, id, false)
	} else {
		status, err = f.WaitRequests(ctx, []string{id}, f.caller.OwnerID, f.private, WaitOptions{})
	}
	if err == nil && (status.RequestID != id || status.AwaitingAnswer == finished) {
		f.Fatalf("unexpected wait result: request %q, awaiting answer %t", status.RequestID, status.AwaitingAnswer)
	}
	return err
}
