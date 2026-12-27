package core

import (
	"errors"
	"fmt"
	"log"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// ErrInterruptRefused marks a message with delivery interrupt that the
// service does not send that way. Its message names the reason. Nothing
// changed: the running request keeps running and no request was recorded.
var ErrInterruptRefused = errors.New("interrupt refused")

// interruptAction is the cancel action of a request that a message with
// delivery interrupt stopped.
const interruptAction = "interrupt"

// planDeliveryLocked decides, before anything changes, what the message's
// delivery mode does to the worker, or refuses it.
func (s *Service) planDeliveryLocked(run *workerRun, input SubmitInput, sender Sender) (deliveryPlan, error) {
	switch input.Delivery {
	case DeliveryInterrupt:
		return s.planInterruptLocked(run, input.WorkerOwner, sender)
	case DeliveryNow:
		return s.planNowLocked(run, input.WorkerOwner, sender)
	default:
		return deliveryPlan{}, nil
	}
}

// planInterruptLocked plans a message that interrupts the running request.
// The message goes ahead of the queued ones either way. An idle worker has
// nothing to stop and takes it as a normal submit, as does a worker whose
// running request is already being canceled: the message starts when that
// stop is done. Only a stop is refused, for these reasons:
//   - the worker belongs to another conversation, or to one the caller cannot
//     name (the rule of cancel; the user may interrupt any worker),
//   - the runtime ends its session when a turn is stopped, so the message
//     would not continue it.
//
// A restart hand-over was refused before this (no worker takes a request
// while its request is being handed over).
func (s *Service) planInterruptLocked(run *workerRun, caller WorkerOwner, sender Sender) (deliveryPlan, error) {
	plan := deliveryPlan{front: true}
	if run.active == nil || run.active.isCanceled() {
		return plan, nil
	}

	access := workerCaller{ownerID: caller.OwnerID, allWorkers: sender != Coordinator}
	if reason := access.refusal(run.worker.OwnerID, interruptWorkerAction); reason != "" {
		return deliveryPlan{}, refuseInterrupt(reason)
	}
	source := CancelSource{Source: CancelFromTUI, Action: interruptAction}
	if sender == Coordinator {
		caller = caller.normalized()
		source = CancelSource{Source: CancelFromCoordinator, Action: interruptAction, OwnerID: caller.OwnerID, OwnerLabel: caller.OwnerLabel}
	}
	if reason := s.stopEndsSession(run); reason != "" {
		return deliveryPlan{}, refuseInterrupt(reason + "; send the message with the default delivery (queue), or cancel the request first")
	}

	if run.active.sending != nil {
		return deliveryPlan{}, refuseInterrupt("a message sent now is being handed to the running turn; interrupt again in a moment")
	}

	plan.stop, plan.target = &source, run.active
	return plan, nil
}

func refuseInterrupt(reason string) error {
	return fmt.Errorf("%w: %s", ErrInterruptRefused, reason)
}

// stopEndsSession returns why stopping a turn of the worker ends its runtime
// session, or "" when the session stays for the next request. A backend that
// does not say is taken not to keep it, and a worker whose runtime ended its
// session at a cancel does not keep it either.
func (s *Service) stopEndsSession(run *workerRun) string {
	if run.stopEndedSession != "" {
		return run.stopEndedSession
	}
	w := run.worker
	backend, err := s.backendFor(w.Runtime)
	if err != nil {
		return err.Error()
	}
	reporter, ok := backend.(worker.SessionAfterStop)
	if !ok {
		return w.Runtime.Label() + " does not say that it keeps its session when a turn is stopped"
	}

	return reporter.StopEndsSession(worker.Descriptor{Runtime: worker.Runtime(w.Runtime.orDefault()), Role: worker.Role(w.Role)})
}

// ContextLoss reports that a message with delivery interrupt ended the
// worker's runtime session. The new request runs in a new session that knows
// the earlier conversation only from short excerpts, so the worker may miss
// the interrupted request's task. The service does not send that task again
// on its own: the coordinating agent resends it if the work should go on.
type ContextLoss struct {
	// Reason says why the session ended.
	Reason string `json:"reason"`
	// ResendRequestID is the interrupted request whose task the coordinating
	// agent can send again.
	ResendRequestID string `json:"resend_request_id"`
	// Notice tells the coordinating agent what was lost and how to resend.
	Notice string `json:"notice"`
}

// stalledSessionEnds is the reason the stop of a stalled request ends its
// session (finishTurn).
const stalledSessionEnds = "the interrupted request had stalled, and Better Orchestrator ends a stalled session so its fault does not carry into the next request"

func interruptContextLoss(runtime Runtime, interrupted, reason string) *ContextLoss {
	return &ContextLoss{
		Reason: reason, ResendRequestID: interrupted,
		Notice: fmt.Sprintf("The interrupt ends the worker's %s session: %s. This request runs in a new session that has only short excerpts "+
			"of the earlier conversation, so the worker may not know the full task of request %s. Better Orchestrator does not send it again. "+
			"To continue that task, send it again with submit_request to this worker; request_status %s shows it.",
			runtime.Label(), reason, interrupted, interrupted),
	}
}

// noteInterruptContextLossLocked records on the request that interrupted
// request, once its stop ended the worker's session, that the new request
// starts without that session, unless the next session resumes the stored
// one or the receipt already said so.
func (s *Service) noteInterruptContextLossLocked(run *workerRun, request *requestRun, reason string) {
	successor, found := s.requests[request.request.InterruptedBy]
	if request.request.InterruptedBy == "" || !found || successor.request.ContextLoss != nil || s.resumesStoredSessionLocked(run) {
		return
	}
	successor.request.ContextLoss = interruptContextLoss(run.worker.Runtime, request.request.RequestID, reason)
	if err := s.checkpoint(&successor.request); err != nil {
		log.Printf("record the context loss of request %s: %v", successor.request.RequestID, err)
	}
}

// resumesStoredSessionLocked reports whether the worker's next session
// continues the stored one: the service asks for it (backendRequest), and the
// runtime can (worker.StoredSessionResumer). Codex and Claude Code open a new
// session with excerpts instead.
func (s *Service) resumesStoredSessionLocked(run *workerRun) bool {
	if !run.resumeStoredSession || run.worker.startsFreshSession {
		return false
	}
	backend, err := s.backendFor(run.worker.Runtime)
	if err != nil {
		return false
	}
	resumer, ok := backend.(worker.StoredSessionResumer)
	return ok && resumer.ResumesStoredSession()
}
