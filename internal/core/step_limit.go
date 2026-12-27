package core

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// A read-only worker may start with a step limit (max_steps): once a request
// of it reached that many steps, the service asks the worker exactly once,
// through Send now, to answer with its result so far. Where the runtime
// cannot take a message mid-turn, or might run it as a turn of its own, the
// request records a notice instead. Nothing is canceled and no turn of its
// own is started.

// StepLimit says what became of a request's step limit.
type StepLimit struct {
	MaxSteps  int       `json:"max_steps"`
	ReachedAt time.Time `json:"reached_at"`
	// Outcome is asking while the runtime takes the request for the result,
	// then asked, unknown or not_asked.
	Outcome string `json:"outcome"`
	// Note explains the outcome.
	Note string `json:"note,omitempty"`
}

// The outcomes of a step limit.
const (
	StepLimitAsking   = "asking"
	StepLimitAsked    = "asked"
	StepLimitUnknown  = "unknown"
	StepLimitNotAsked = "not_asked"
)

// stepLimitKind is the kind of the step that shows the step limit.
const stepLimitKind = "step limit reached"

const stepLimitItemID = "step-limit"

const stepLimitAskedNote = "The worker was asked once to answer now with its result so far."

const stepLimitStoppedNote = "The service stopped before the runtime confirmed the request for the result; it may or may not have reached the worker."

// validateMaxSteps accepts a step limit of at least one step for a
// read-only worker.
func validateMaxSteps(role string, maxSteps *int) error {
	if maxSteps == nil {
		return nil
	}
	if role != readOnly {
		return errors.New("max_steps applies only to read-only workers")
	}
	if *maxSteps < 1 {
		return errors.New("max_steps must be at least 1")
	}
	return nil
}

// stepLimitPrompt is the message that asks the worker for its result.
func stepLimitPrompt(maxSteps int) string {
	return fmt.Sprintf("You have reached the step limit of %d steps for this task. Stop investigating now and answer with your result so far: "+
		"what you found, what you checked, and what remains open.", maxSteps)
}

// noteStepLocked counts a new step of the runtime in request. At the
// worker's step limit it records that the limit was reached and asks the
// worker for its result, once per request. The turn's end waits for that
// (awaitSendNow), so the outcome is part of the request before its reply.
func (s *Service) noteStepLocked(run *workerRun, request *requestRun) {
	request.steps++
	limit := run.worker.MaxSteps
	if limit == nil || run.worker.Role != readOnly || request.steps < *limit ||
		request.request.StepLimit != nil || request.isCanceled() {
		return
	}

	now := time.Now().UTC()
	request.request.StepLimit = &StepLimit{MaxSteps: *limit, ReachedAt: now, Outcome: StepLimitAsking}
	request.request.ToolGroups = append(request.request.ToolGroups, ToolGroup{
		ItemID: stepLimitItemID, Kind: stepLimitKind, Call: fmt.Sprintf("%d steps", *limit), Status: toolRunning, StartedAt: now,
	})
	// Saved before the runtime gets the message: a service that ends
	// meanwhile still shows that the limit was reached (recovery).
	s.persistProgress(request)
	asking := make(chan struct{})
	request.askingForResult = asking
	go s.askForResult(run, request, *limit, asking)
}

// askForResult sends the step limit's message into the running turn and
// records what became of it. It asks only through a runtime that takes the
// message into the running turn or refuses it: the limit never costs a turn
// of its own, which a message arriving as the turn ends would start in the
// other runtimes (docs/send-now.md, "Late messages").
func (s *Service) askForResult(run *workerRun, request *requestRun, maxSteps int, asking chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer func() {
		request.askingForResult = nil
		close(asking)
	}()

	outcome, note := StepLimitNotAsked, ""
	switch reason := request.steering.Unavailable(); {
	case reason != "":
		note = "The worker was not asked for its result: this runtime cannot take a message mid-turn (" + reason + "). " + stepLimitWaitAdvice
	case !s.steeringStaysInTurn(run.worker.Runtime):
		note = fmt.Sprintf("The worker was not asked for its result: %s may run a message that arrives as its turn ends as a turn of its own, "+
			"and the step limit never costs an extra turn. %s", run.worker.Runtime.Label(), stepLimitWaitAdvice)
	default:
		_, err := s.sendNowLocked(s.context, run, request, SubmitInput{Task: stepLimitPrompt(maxSteps)}, ServiceActor, nil)
		outcome, note = stepLimitOutcome(err)
	}
	// A late confirmation can have settled the outcome while the service
	// lock was released for the delivery.
	if request.request.StepLimit.Outcome != StepLimitAsking {
		return
	}
	s.settleStepLimitLocked(request, outcome, note)
}

// stepLimitWaitAdvice tells the coordinating agent what is left to it when
// the worker was not asked for its result.
const stepLimitWaitAdvice = "Wait for its reply, or cancel it."

// steeringStaysInTurn reports whether the runtime's messages sent now join
// the running turn or are refused (worker.TurnBoundSteering).
func (s *Service) steeringStaysInTurn(runtime Runtime) bool {
	backend, err := s.backendFor(runtime)
	if err != nil {
		return false
	}
	bound, ok := backend.(worker.TurnBoundSteering)
	return ok && bound.SteeringStaysInTurn()
}

// stepLimitOutcome words what the delivery of the step limit's message
// returned for the reader of step_limit: the cause, without the advice
// Send now gives the sender of a message.
func stepLimitOutcome(err error) (outcome, note string) {
	var unknown *sendNowUnknownError
	var refusal *sendNowRefusal
	switch {
	case err == nil:
		return StepLimitAsked, stepLimitAskedNote
	case errors.As(err, &unknown) && unknown.stopping:
		return StepLimitUnknown, stepLimitStoppedNote
	case errors.As(err, &unknown):
		return StepLimitUnknown, "The worker may or may not have read the request for its result: " + unknown.why +
			". If the runtime confirms it later, while the request runs, sent_now lists it and the outcome becomes asked."
	case errors.Is(err, worker.ErrNoRunningTurn):
		note := "The worker was not asked for its result: there was no turn that takes messages, because the turn had not started yet or was ending"
		var noTurn *worker.NoRunningTurnError
		if errors.As(err, &noTurn) {
			note += " (" + noTurn.Reason + ")"
		}
		return StepLimitNotAsked, note + "."
	case errors.Is(err, errRequestEnding):
		return StepLimitNotAsked, "The worker was not asked for its result: the request ended or was being stopped."
	case errors.As(err, &refusal) && refusal.cause != nil:
		return StepLimitNotAsked, "The worker was not asked for its result: the runtime refused the message (" + refusal.cause.Error() + ")."
	default:
		return StepLimitNotAsked, "The worker was not asked for its result: " + err.Error()
	}
}

// settleStepLimitLocked records the outcome of the request's step limit and
// finishes the step that shows it.
func (s *Service) settleStepLimitLocked(request *requestRun, outcome, note string) {
	limit := *request.request.StepLimit
	limit.Outcome, limit.Note = outcome, note
	request.request.StepLimit = &limit
	settleStepLimitGroup(&request.request, completed, note)
	s.persistProgress(request)
}

// settleStepLimitGroup ends the step that shows the step limit with status.
func settleStepLimitGroup(request *Request, status, note string) {
	for i := range request.ToolGroups {
		group := &request.ToolGroups[i]
		if group.Kind == stepLimitKind && group.ItemID == stepLimitItemID {
			group.Status, group.Output = status, note
		}
	}
}

// confirmStepLimitLateLocked marks the step limit of request asked once the
// runtime confirmed its message late: after the outcome was reported
// unknown, or while the delivery that gives up on it has not returned yet.
func (s *Service) confirmStepLimitLateLocked(request *requestRun, message *pendingSentNow) {
	limit := request.request.StepLimit
	if message.Sender != ServiceActor || limit == nil || message.Text != stepLimitPrompt(limit.MaxSteps) ||
		(limit.Outcome != StepLimitUnknown && limit.Outcome != StepLimitAsking) {
		return
	}
	s.settleStepLimitLocked(request, StepLimitAsked, stepLimitAskedNote+" The runtime confirmed it late.")
}

// recoverStepLimit leaves the outcome of a step limit the service was still
// asking about when it stopped unknown. The request does not run again, so
// nothing asks a second time.
func recoverStepLimit(request *Request) {
	if request.StepLimit == nil || request.StepLimit.Outcome != StepLimitAsking {
		return
	}
	limit := *request.StepLimit
	limit.Outcome, limit.Note = StepLimitUnknown, stepLimitStoppedNote
	request.StepLimit = &limit
	settleStepLimitGroup(request, interrupted, stepLimitStoppedNote)
}

// withoutStepLimitRequests leaves out the service's requests for a result
// at the step limit. They belong to the run that reached its limit: a run
// that repeats, carries or restarts its task counts its own steps.
func withoutStepLimitRequests(messages []SentNowMessage) []SentNowMessage {
	return slices.DeleteFunc(slices.Clone(messages), func(message SentNowMessage) bool { return message.Sender == ServiceActor })
}
