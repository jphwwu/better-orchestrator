package core

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// A read-only worker may start with a step limit (max_steps): once a request
// of it reached that many steps, the service asks the worker exactly once,
// through Send now, to answer with its result so far. Where the runtime
// cannot take a message mid-turn, the request records a notice instead.
// Nothing is canceled and no turn of its own is started.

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
// records what became of it.
func (s *Service) askForResult(run *workerRun, request *requestRun, maxSteps int, asking chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer func() {
		request.askingForResult = nil
		close(asking)
	}()

	outcome, note := StepLimitNotAsked, ""
	if reason := request.steering.Unavailable(); reason != "" {
		note = "The worker was not asked for its result: this runtime cannot take a message mid-turn (" + reason + "). " +
			"Wait for its reply, or cancel it."
	} else {
		_, err := s.sendNowLocked(s.context, run, request, SubmitInput{Task: stepLimitPrompt(maxSteps)}, ServiceActor, nil)
		switch {
		case err == nil:
			outcome, note = StepLimitAsked, stepLimitAskedNote
		case errors.Is(err, ErrSendNowUnknown) && s.context.Err() != nil:
			outcome, note = StepLimitUnknown, stepLimitStoppedNote
		case errors.Is(err, ErrSendNowUnknown):
			outcome = StepLimitUnknown
			note = fmt.Sprintf("The runtime did not answer the request for the result within %s; it may or may not have reached the worker. "+
				"If the runtime confirms it later, sent_now lists it.", sendNowTimeout)
		default:
			note = "The worker was not asked for its result: " + err.Error()
		}
	}
	s.settleStepLimitLocked(request, outcome, note)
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
// runtime confirmed its message after the outcome was reported unknown.
func (s *Service) confirmStepLimitLateLocked(request *requestRun, message *pendingSentNow) {
	limit := request.request.StepLimit
	if message.Sender != ServiceActor || limit == nil || limit.Outcome != StepLimitUnknown || message.Text != stepLimitPrompt(limit.MaxSteps) {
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
