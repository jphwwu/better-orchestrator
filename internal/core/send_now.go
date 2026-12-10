package core

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// ErrSendNowRefused marks a message with delivery now that the service does
// not send into the running turn. Its message names the reason. Nothing
// changed: the running request goes on and no message was recorded.
var ErrSendNowRefused = errors.New("send now refused")

// sendNowUnsupported is the refusal for a worker whose runtime session cannot
// take a message while a turn runs (docs/send-now.md).
const sendNowUnsupported = "this runtime cannot take a message mid-turn; use interrupt & send or queue it"

// sentNowKind is the kind of the step that records a message sent into the
// running turn.
const sentNowKind = "message sent now"

// sendNowTimeout bounds handing a message to the running turn.
const sendNowTimeout = 10 * time.Second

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
}

// newSteering is a request's way into its running turn.
func newSteering() *worker.Steering { return &worker.Steering{} }

func refuseSendNow(reason string) error {
	return fmt.Errorf("%w: %s", ErrSendNowRefused, reason)
}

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

	if sender == Coordinator {
		if reason := foreignWorker(run.worker, caller.normalized(), "send to"); reason != "" {
			return deliveryPlan{}, refuseSendNow(reason)
		}
	}
	if run.active.isCanceled() {
		return deliveryPlan{}, refuseSendNow("the running request is being stopped; send the message with the default delivery (queue)")
	}
	if reason := run.active.steering.Unavailable(); reason != "" {
		return deliveryPlan{}, refuseSendNow(sendNowUnsupported + " (" + reason + ")")
	}

	return deliveryPlan{into: run.active}, nil
}

// sendNowLocked hands the message to the running turn of target and records
// it as a step of that request. It releases the service lock while the
// runtime takes the message, because the runtime's events need the lock
// meanwhile.
func (s *Service) sendNowLocked(run *workerRun, target *requestRun, input SubmitInput, sender Sender) (Receipt, error) {
	if input.SubmissionID != "" {
		if s.sendingNow[input.SubmissionID] {
			return Receipt{}, errors.New("a message with this submission ID is being sent; retry to get its receipt")
		}
		s.sendingNow[input.SubmissionID] = true
		defer delete(s.sendingNow, input.SubmissionID)
	}

	steering := target.steering
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(s.context, sendNowTimeout)
	err := steering.Send(ctx, input.Task)
	cancel()
	s.mu.Lock()

	if errors.Is(err, worker.ErrNoRunningTurn) {
		reason := "the running request has no turn that takes messages now: it has not started its turn yet, or it ended it and finishes; " +
			"send the message with the default delivery (queue), or try again"
		if detail := err.Error(); detail != worker.ErrNoRunningTurn.Error() {
			reason += " (" + detail + ")"
		}
		return Receipt{}, refuseSendNow(reason)
	}
	if err != nil {
		return Receipt{}, fmt.Errorf("%w: the runtime did not take the message: %v", ErrSendNowRefused, err)
	}

	now := time.Now().UTC()
	request := &target.request
	request.SentNow = append(request.SentNow, SentNowMessage{Text: input.Task, Sender: sender, SentAt: now, SubmissionID: input.SubmissionID})
	request.ToolGroups = append(request.ToolGroups, ToolGroup{
		ItemID: "sent-now-" + strconv.Itoa(len(request.SentNow)), Kind: sentNowKind, Call: input.Task,
		Output: "Sent by the " + string(sender) + " into the running turn", Status: completed, StartedAt: now,
	})
	if run.active == target && !target.isCanceled() {
		run.worker.LatestActivity = "Took a message sent now"
	}
	if sender == Coordinator && input.WorkerOwner.OwnerID != "" && run.worker.OwnerID == "" {
		if owner, err := s.adoptOwnerLocked(input.WorkerOwner, input.ConversationLabel); err == nil {
			run.worker.WorkerOwner = owner
		}
	}
	if input.SubmissionID != "" {
		s.submissions[input.SubmissionID] = target
	}
	s.persistProgress(run, target)

	return target.sentNowReceipt(), nil
}

// sentNowReceipt is the receipt of a message that went into the running
// turn: it names the request the message joined.
func (r *requestRun) sentNowReceipt() Receipt {
	return Receipt{WorkerID: r.request.WorkerID, RequestID: r.request.RequestID, Runtime: r.request.Runtime, SentIntoRunningRequest: true}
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
