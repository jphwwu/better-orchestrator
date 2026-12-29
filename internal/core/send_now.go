package core

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// ErrSendNowRefused marks a message with delivery now that the service does
// not send into the running turn. Its message names the reason. Nothing
// changed: the running request goes on and no message was recorded.
var ErrSendNowRefused = errors.New("send now refused")

// ErrSendNowUnknown marks a message with delivery now whose outcome is
// unknown because the runtime did not answer in time. The message may
// still have reached the turn, and a late confirmation can record it.
var ErrSendNowUnknown = errors.New("send now outcome unknown")

// sendNowUnsupported is the refusal for a worker whose runtime session cannot
// take a message while a turn runs (docs/send-now.md), with the reason. It
// names interrupt only where the runtime takes one: interruptUnavailable is
// why it does not, or "".
func sendNowUnsupported(reason, interruptUnavailable string) string {
	alternatives := "use interrupt & send or queue it"
	if interruptUnavailable != "" {
		alternatives = "queue it"
	}
	return "this runtime cannot take a message mid-turn (" + reason + "); " + alternatives
}

// sentNowKind is the kind of the step that records a message sent into the
// running turn.
const sentNowKind = "message sent now"

// SendNowConfirmationWindow bounds the runtime's time to confirm a message.
const SendNowConfirmationWindow = 10 * time.Second

var sendNowTimeout = SendNowConfirmationWindow

// SentNowMessage is a message that went into a request's running turn
// (delivery now). It belongs to the request: its steps show it, the review
// checks the changes against the task and these messages, and no request of
// its own is recorded.
type SentNowMessage struct {
	Text   string    `json:"text"`
	Sender Sender    `json:"sender"`
	SentAt time.Time `json:"sent_at"`
	// SubmissionID is the coordinating agent's submission ID, so that a
	// retry returns the receipt instead of sending the message again.
	SubmissionID string `json:"submission_id,omitempty"`
	// ConfirmedLate marks a message the runtime confirmed only after Send
	// now had reported its outcome unknown.
	ConfirmedLate bool `json:"confirmed_late,omitempty"`
}

// SentNowForGroup links the confirmed message to the step recorded for it.
func (r Request) SentNowForGroup(group ToolGroup) (SentNowMessage, bool) {
	if group.Kind != sentNowKind || group.TurnID != "" {
		return SentNowMessage{}, false
	}
	number, err := strconv.Atoi(strings.TrimPrefix(group.ItemID, "sent-now-"))
	if err != nil || number < 1 || number > len(r.SentNow) || group.ItemID != "sent-now-"+strconv.Itoa(number) {
		return SentNowMessage{}, false
	}
	return r.SentNow[number-1], true
}

// pendingSentNow pairs the recorded message with its request-local delivery ID.
type pendingSentNow struct {
	SentNowMessage
	id uint64
	// owner and label are the sending conversation's, which takes over a
	// worker without one once the runtime confirmed the message.
	owner WorkerOwner
	label string
}

// newSteering is a request's way into its running turn.
func newSteering() *worker.Steering { return &worker.Steering{} }

func refuseSendNow(reason string) error {
	return fmt.Errorf("%w: %s", ErrSendNowRefused, reason)
}

// sendNowRefusal is ErrSendNowRefused that keeps what refused the message,
// so the service's own messages can word it for their reader (step_limit).
type sendNowRefusal struct {
	text string
	// cause is errRequestEnding, worker.ErrNoRunningTurn or the runtime's
	// error.
	cause error
}

func (e *sendNowRefusal) Error() string   { return e.text }
func (e *sendNowRefusal) Unwrap() []error { return []error{ErrSendNowRefused, e.cause} }

// errRequestEnding is why a message finds no running request to join.
var errRequestEnding = errors.New("the running request ended or is being stopped")

// sendNowUnknownError is ErrSendNowUnknown with why the outcome is unknown.
type sendNowUnknownError struct {
	text string
	why  string
	// stopping is set when the service stopped before the runtime answered.
	stopping bool
}

func (e *sendNowUnknownError) Error() string        { return e.text }
func (e *sendNowUnknownError) Is(target error) bool { return target == ErrSendNowUnknown }

// planNowLocked plans a message that goes into the running turn. An idle
// worker has no turn and takes it as a normal submit. Everything else that
// cannot take it is refused, never queued or interrupted silently:
//   - the worker belongs to another conversation, or to one the caller cannot
//     name (the rule of interrupt; the user may send to any worker),
//   - the running request is being stopped,
//   - the runtime session says it cannot take a message mid-turn.
//
// A request that has not started its turn yet, or has ended it and runs its
// check, is refused when the message finds no turn (sendNowLocked).
func (s *Service) planNowLocked(run *workerRun, caller WorkerOwner, sender Sender) (deliveryPlan, error) {
	if run.active == nil {
		return deliveryPlan{}, nil
	}

	access := workerCaller{ownerID: caller.OwnerID, allWorkers: sender != Coordinator}
	if reason := access.refusal(run.worker.OwnerID, sendNowWorkerAction); reason != "" {
		return deliveryPlan{}, refuseSendNow(reason)
	}
	if run.active.isCanceled() {
		return deliveryPlan{}, refuseSendNow("the running request is being stopped; send the message with the default delivery (queue)")
	}
	if reason := run.active.steering.Unavailable(); reason != "" {
		return deliveryPlan{}, refuseSendNow(sendNowUnsupported(reason, s.stopEndsSession(run)))
	}

	return deliveryPlan{into: run.active}, nil
}

// sendNowLocked hands the message to the running turn of target and records
// it as a step of that request. It releases the service lock while the
// runtime takes the message, because the runtime's events need the lock
// meanwhile. target.sending stays open until the message is recorded or
// refused: the end of the turn waits for it (awaitSendNow), an interrupt is
// refused meanwhile, and a second message waits for its turn, so messages
// are recorded in the order the runtime took them.
func (s *Service) sendNowLocked(ctx context.Context, run *workerRun, target *requestRun, input SubmitInput, sender Sender, runTarget *runSubmitTarget) (Receipt, error) {
	if input.SubmissionID != "" {
		s.sendingNow[input.SubmissionID] = true
		defer delete(s.sendingNow, input.SubmissionID)
	}
	for target.sending != nil {
		previous := target.sending
		s.mu.Unlock()
		select {
		case <-previous:
		case <-ctx.Done():
		case <-s.context.Done():
		}
		s.mu.Lock()
		if err := s.waitContextError(ctx); err != nil {
			return Receipt{}, err
		}
	}
	// A second sender may have waited above with the service lock released.
	if err := run.checkMessageTargetLocked(input); err != nil {
		return Receipt{}, err
	}
	if runTarget != nil {
		if err := runTarget.checkLocked(run.worker); err != nil {
			return Receipt{}, err
		}
		if runTarget.closed {
			return Receipt{}, errWorkerClosed
		}
	}
	access := workerCaller{ownerID: input.WorkerOwner.OwnerID, allWorkers: sender != Coordinator}
	if reason := access.refusal(run.worker.OwnerID, sendNowWorkerAction); reason != "" {
		return Receipt{}, refuseSendNow(reason)
	}
	if run.active != target || target.isCanceled() {
		return Receipt{}, &sendNowRefusal{
			text:  fmt.Sprintf("%s: %s; send the message with the default delivery (queue)", ErrSendNowRefused, errRequestEnding),
			cause: errRequestEnding,
		}
	}

	sending := make(chan struct{})
	target.sending = sending
	defer func() {
		target.sending = nil
		close(sending)
	}()
	// Until the runtime decides, the message waits for a late confirmation
	// too: a runtime that gives up on it can still report it later.
	target.nextSentNowID++
	message := &pendingSentNow{
		SentNowMessage: SentNowMessage{Text: input.Task, Sender: sender, SentAt: time.Now().UTC(), SubmissionID: input.SubmissionID},
		id:             target.nextSentNowID,
		owner:          input.WorkerOwner, label: input.ConversationLabel,
	}
	target.unconfirmedNow = append(target.unconfirmedNow, message)
	// Written before the runtime gets the message: whatever happens to this
	// process then, its submission ID stays taken.
	if message.SubmissionID != "" {
		target.request.unsettledNow = append(slices.Clip(target.request.unsettledNow), message.SentNowMessage)
		s.saveUnsettledNowLocked(target)
	}
	steering := target.steering
	steering.OnLateConfirmation(func(confirmed worker.SteeringMessage) { s.confirmSentNowLate(run, target, confirmed) })
	s.mu.Unlock()
	deliveryCtx, cancel := context.WithTimeout(s.context, sendNowTimeout)
	err := steering.SendMessage(deliveryCtx, worker.SteeringMessage{Text: message.Text, ID: message.id})
	timedOut := deliveryCtx.Err() != nil && s.context.Err() == nil
	cancel()
	s.mu.Lock()
	// A service that stops while it waits cannot tell what the runtime did with
	// the message, whatever the runtime's error says.
	stopping := s.context.Err() != nil
	unknown := err != nil && !errors.Is(err, worker.ErrNoRunningTurn) &&
		(timedOut || stopping || errors.Is(err, worker.ErrDeliveryUnconfirmed))
	if !unknown {
		target.dropUnconfirmed(message)
	}
	if err != nil && !unknown && message.SubmissionID != "" {
		target.request.dropUnsettled(message.SubmissionID)
		s.saveUnsettledNowLocked(target)
	}

	if errors.Is(err, worker.ErrNoRunningTurn) {
		reason := "the running request has no turn that takes messages now: it has not started its turn yet, or it ended it and finishes; " +
			"send the message with the default delivery (queue), or try again"
		var noTurn *worker.NoRunningTurnError
		if errors.As(err, &noTurn) {
			reason += " (" + noTurn.Reason + ")"
		}
		return Receipt{}, &sendNowRefusal{text: refuseSendNow(reason).Error(), cause: err}
	}
	if unknown {
		why := fmt.Sprintf("the runtime did not answer within %s", sendNowTimeout)
		switch {
		case stopping:
			why = "the service stopped before the runtime confirmed it"
		case !timedOut:
			why = err.Error()
		}
		outcome := sendNowOutcomeUnknown(why, target.request.RequestID,
			"If the runtime confirms it later, while the request runs, it appears there once, marked confirmed_late. ")
		outcome.stopping = stopping
		// A late confirmation can already have recorded the receipt while
		// the service lock was released for Send.
		if id := input.SubmissionID; id != "" && s.submissions[id] == nil {
			s.unknownNow[id] = unknownSendNow{workerID: run.worker.ID, task: input.Task, sender: sender, outcome: outcome}
		}
		return Receipt{}, outcome
	}
	if err != nil {
		return Receipt{}, &sendNowRefusal{text: fmt.Sprintf("%s: the runtime did not take the message: %s", ErrSendNowRefused, err), cause: err}
	}

	s.recordSentNowLocked(run, target, message, "Sent by the "+string(sender)+" into the running turn")
	return target.sentNowReceipt(), nil
}

// sendNowOutcomeUnknown is the answer for a message that may or may not have
// reached the turn of the request. later says what can still happen to it, or
// is empty.
func sendNowOutcomeUnknown(why, requestID, later string) *sendNowUnknownError {
	return &sendNowUnknownError{why: why, text: fmt.Sprintf("%s: %s, so the message may or may not have reached the running turn; "+
		"check request_status of %s (sent_now and its steps) and the worker's reply before you send it again. "+
		"%sTo send it again on purpose, use a new submission ID", ErrSendNowUnknown, why, requestID, later)}
}

// saveUnsettledNowLocked persists which messages of the request are still
// unsettled. A failed save costs only the protection against a retry after a
// restart, so the message is handled all the same.
func (s *Service) saveUnsettledNowLocked(target *requestRun) {
	if err := s.checkpoint(&target.request); err != nil {
		log.Printf("record the unsettled send now of %s: %v", target.request.RequestID, err)
	}
}

// dropUnsettled removes a message whose fate the service learned.
func (r *Request) dropUnsettled(submissionID string) {
	r.unsettledNow = slices.DeleteFunc(slices.Clone(r.unsettledNow), func(message SentNowMessage) bool {
		return message.SubmissionID == submissionID
	})
}

// restoreUnsettledSendNow answers retries of the messages a stopped service
// never learned the fate of with that unknown outcome.
func (s *Service) restoreUnsettledSendNow() {
	for _, run := range s.requests {
		request := run.request
		for _, message := range request.unsettledNow {
			id := message.SubmissionID
			if s.submissions[id] != nil {
				continue
			}
			s.unknownNow[id] = unknownSendNow{workerID: request.WorkerID, task: message.Text, sender: message.Sender,
				outcome: sendNowOutcomeUnknown("the runtime had not confirmed it when the service stopped", request.RequestID, "")}
		}
	}
}

// recordSentNowLocked records a message the runtime took as a step of the
// running request, with output for the step, and gives a worker without a
// conversation to the one that sent it.
func (s *Service) recordSentNowLocked(run *workerRun, target *requestRun, message *pendingSentNow, output string) {
	request := &target.request
	request.SentNow = append(request.SentNow, message.SentNowMessage)
	request.ToolGroups = append(request.ToolGroups, ToolGroup{
		ItemID: "sent-now-" + strconv.Itoa(len(request.SentNow)), Kind: sentNowKind, Call: message.Text,
		Output: output, Status: completed, StartedAt: time.Now().UTC(),
	})
	if run.active == target && !target.isCanceled() {
		run.worker.LatestActivity = "Took a message sent now"
	}
	if message.SubmissionID != "" {
		request.dropUnsettled(message.SubmissionID)
		delete(s.unknownNow, message.SubmissionID)
		s.submissions[message.SubmissionID] = target
	}
	owner := run.worker.WorkerOwner
	if message.Sender == Coordinator && message.owner.OwnerID != "" && owner.OwnerID == "" {
		if adopted, err := s.adoptOwnerLocked(message.owner, message.label); err == nil {
			owner = adopted
		} else {
			log.Printf("adopt owner after send now for %s: %v", request.RequestID, err)
		}
	}
	if err := s.saveSentNow(run, *request, owner); err != nil {
		log.Printf("record send now for %s: %v", request.RequestID, err)
	}
}

// confirmSentNowLate records a message whose Send now reported the outcome
// unknown once the runtime confirmed it after all (Steering.ConfirmLate).
// It is recorded once, and only while the request runs, so it is part of the
// request before its reply is delivered. A confirmation of a message that is
// not waiting, or that comes after the request was stopped, records nothing.
func (s *Service) confirmSentNowLate(run *workerRun, target *requestRun, confirmed worker.SteeringMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Interrupt takes the carried messages and stops the request under
	// this same lock. Only confirmations accepted before it are carried.
	if target.isCanceled() {
		return
	}
	select {
	case <-target.done:
		log.Printf("request %s: the runtime confirmed a message sent now after the request ended; it is not recorded", target.request.RequestID)
		return
	default:
	}
	for _, message := range target.unconfirmedNow {
		if message.Text != confirmed.Text || (confirmed.ID != 0 && message.id != confirmed.ID) {
			continue
		}
		target.dropUnconfirmed(message)
		message.ConfirmedLate = true
		s.recordSentNowLocked(run, target, message, "Sent by the "+string(message.Sender)+
			" into the running turn; the runtime confirmed it late, after Send now had reported the outcome unknown")
		s.confirmStepLimitLateLocked(target, message)
		return
	}
	log.Printf("request %s: the runtime confirmed a message sent now that is not waiting for a confirmation", target.request.RequestID)
}

// dropUnconfirmed removes a message from those waiting for a confirmation.
func (r *requestRun) dropUnconfirmed(message *pendingSentNow) {
	r.unconfirmedNow = slices.DeleteFunc(r.unconfirmedNow, func(waiting *pendingSentNow) bool { return waiting == message })
}

// awaitSendNow returns once no message sent now is being handed to the turn
// of request, and the service no longer asks it for its result at the step
// limit. The turn's end calls it before it finishes the request, so a
// message the runtime took is recorded before the request's reply, check and
// review task.
func (s *Service) awaitSendNow(request *requestRun) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for request.sending != nil || request.askingForResult != nil {
		waiting := request.askingForResult
		if waiting == nil {
			waiting = request.sending
		}
		s.mu.Unlock()
		<-waiting
		s.mu.Lock()
	}
}

// carriedSentNowHeading introduces the messages sent now into the requests a
// task stopped with delivery interrupt. They are older than the task, so the
// task wins where they differ.
const carriedSentNowHeading = "These messages were sent into the request this task stopped, before this task; it may not have read them all. " +
	"This task came after them and overrides them where they differ:"

// repeatedSentNowHeading introduces the messages sent now into the failed
// run that a retry repeats.
const repeatedSentNowHeading = "These messages were sent into the earlier run of this task, which failed, in this order. Follow them as later instructions:"

// restartedSentNowHeading introduces the messages sent now into the run that
// a restart on another model repeats, and into the runs that one repeated.
const restartedSentNowHeading = "While earlier runs of this task worked, these messages were sent into them, in this order. Follow them as later instructions:"

// runSentNowNotes is what the runtime gets after the task of request about
// the messages sent now into other runs: those of the requests it stopped,
// which came before the task, then those of the failed run it repeats, which
// came after it.
func runSentNowNotes(request Request) string {
	return sentNowNote(request.CarriedSentNow, carriedSentNowHeading) + sentNowNote(request.RepeatedSentNow, repeatedSentNowHeading)
}

// sentNowNotes is what a restart of request gives the new worker after the
// task: the messages of the requests it stopped, which came before it, then
// under laterHeading those sent into the runs it repeats and into its own
// run, which came after it.
func sentNowNotes(request Request, laterHeading string) string {
	later := append(slices.Clone(request.RepeatedSentNow), withoutStepLimitRequests(request.SentNow)...)
	return sentNowNote(request.CarriedSentNow, carriedSentNowHeading) + sentNowNote(later, laterHeading)
}

// sentNowNote lists messages sent now under heading, or is empty.
func sentNowNote(messages []SentNowMessage, heading string) string {
	if len(messages) == 0 {
		return ""
	}

	var note strings.Builder
	note.WriteString("\n\n" + heading + "\n")
	for _, message := range messages {
		fmt.Fprintf(&note, "\n- From the %s: %s", message.Sender, message.Text)
	}
	return note.String()
}

// sentNowReceipt is the receipt of a message that went into the running
// turn: it names the request the message joined.
func (r *requestRun) sentNowReceipt() Receipt {
	return Receipt{WorkerID: r.request.WorkerID, RequestID: r.request.RequestID, Runtime: r.request.Runtime, SentIntoRunningRequest: true}
}

// unknownSendNow is a message sent now under a submission ID that may or may
// not have reached the running turn.
type unknownSendNow struct {
	workerID string
	task     string
	sender   Sender
	outcome  error
}

// replay answers a retry of the message with its unknown outcome, whatever
// delivery mode the retry names, because any of them could send it twice.
func (u unknownSendNow) replay(input submission, task string, sender Sender) (Receipt, bool, error) {
	if input.Target != u.workerID || task != u.task || sender != u.sender {
		return Receipt{}, true, errors.New("submission ID is already associated with a different submission")
	}
	return Receipt{}, true, u.outcome
}

// replaySentNowLocked returns the receipt of a message with the submission
// ID that went into the running turn of request, if it is one.
func replaySentNowLocked(request *requestRun, input submission, task string, sender Sender) (Receipt, bool, error) {
	for _, message := range request.request.SentNow {
		if message.SubmissionID != input.ID {
			continue
		}
		if message.Text != task || message.Sender != sender || input.Delivery != DeliveryNow || input.Target != request.request.WorkerID {
			return Receipt{}, true, errors.New("submission ID is already associated with a different submission")
		}
		return request.sentNowReceipt(), true, nil
	}

	return Receipt{}, false, nil
}

// noteSendNowSupport records, as the request is taken, why its worker's
// session cannot take a message mid-turn when the backend knows it before
// its Run starts. The TUI then shows Send now disabled, and a refusal names
// the runtime's reason, from the start of the request.
func (s *Service) noteSendNowSupport(request *requestRun, w Worker, session worker.Session) {
	backend, err := s.backendFor(w.Runtime)
	if err != nil {
		return
	}
	support, ok := backend.(worker.SendNowSupport)
	if !ok {
		return
	}

	descriptor := s.describeWorker(w, nil)
	descriptor.StateDirectories = s.stateDirectories()
	if reason := support.SendNowUnavailable(session, descriptor); reason != "" {
		request.steering.Unsupported(reason)
	}
}
