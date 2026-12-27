package opencode

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// steeringMethod is OpenCode's ACP extension that adds a message to the
// running prompt (docs/send-now.md). OpenCode 2.5 offers it and says so with
// _meta.steering.supported in its initialize answer.
const steeringMethod = "_session/steering"

// noSteering is why a session of an OpenCode that does not offer steering
// cannot take a message while a turn runs.
const noSteering = "this OpenCode does not offer ACP steering (" + steeringMethod + "); OpenCode 2.5 does"

// offerSendNow attaches sendNow to the request's steering while the prompt
// runs, or says why the session cannot take messages.
func (s *Session) offerSendNow() (detach func()) {
	if !s.canSteer {
		s.Steering.Unsupported(noSteering)
		return func() {}
	}

	return s.Steering.Attach(s.sendNow)
}

// sendNow hands text to the running prompt with _session/steering and waits
// for OpenCode's answer. OpenCode delivers the message before the agent's
// next model call, also in the middle of its work; it answers
// promptRequired when no prompt runs. It runs outside the goroutine that
// waits for the prompt, so the answer comes back through the reader
// (takeSteerAnswer).
func (s *Session) sendNow(ctx context.Context, text string) error {
	params := object{"sessionId": s.sessionID, "prompt": []object{{"type": "text", "text": text}}}
	written := false
	event, err := s.sentNow.Call(ctx, s.stopped, func(id string) error {
		raw, _ := json.Marshal(id)
		if err := s.send(ctx, message{ID: raw, Method: steeringMethod, Params: marshal(params)}); err != nil {
			return fmt.Errorf("send the message to OpenCode: %w", err)
		}
		written = true
		return nil
	})
	// Once the message left, the turn may have taken it unless OpenCode says
	// otherwise: however the wait ended, and whatever answer it cannot read.
	if err != nil && written {
		return fmt.Errorf("%w: %w", worker.ErrDeliveryUnconfirmed, err)
	}
	if err != nil {
		return err
	}

	if event.Error != nil {
		return fmt.Errorf("OpenCode refused the message (ACP code %d)", event.Error.Code)
	}
	switch steeringOutcome(event) {
	case "injected":
		return nil
	case "promptRequired":
		return worker.ErrNoRunningTurn
	case "":
		return fmt.Errorf("%w: OpenCode returned an invalid %s response", worker.ErrDeliveryUnconfirmed, steeringMethod)
	default:
		return fmt.Errorf("%w: OpenCode answered the message with outcome %q", worker.ErrDeliveryUnconfirmed, steeringOutcome(event))
	}
}

// steeringOutcome is the outcome of a _session/steering answer, or "" when
// the answer has none.
func steeringOutcome(event message) string {
	var result struct {
		Outcome string `json:"outcome"`
	}
	if event.Error != nil || json.Unmarshal(event.Result, &result) != nil {
		return ""
	}
	return result.Outcome
}

// takeSteerAnswer passes the answer to a waiting sendNow and reports whether
// event was one.
func (s *Session) takeSteerAnswer(event message) bool {
	if event.Method != "" || len(event.ID) == 0 {
		return false
	}
	var id string
	if json.Unmarshal(event.ID, &id) != nil {
		return false
	}

	if !s.sentNow.Answer(id, event) {
		return false
	}

	// The reader handles the next event only after this, so a session
	// update that follows the answer clears the mark.
	if steeringOutcome(event) == "injected" {
		s.injectedUnseen.Store(true)
	}
	return true
}

// continueWithSentNow is the prompt that runs a message sent now that
// OpenCode took after its turn had stopped working.
const continueWithSentNow = "Continue with the message sent during your turn."

// continueForSentNow reports whether a prompt that ended with stopReason
// left a message sent now unread. OpenCode checks for a running turn and
// only then queues the message without resuming the session, so a turn that
// ends in between keeps it queued: the message was injected, and OpenCode
// sent no update after that answer before the prompt returned.
func (s *Session) continueForSentNow(stopReason string) bool {
	switch stopReason {
	case "end_turn", "stop_sequence":
		return s.injectedUnseen.Swap(false)
	default:
		return false
	}
}

// SendNowUnavailable says before a turn runs that the worker's open session
// is of an OpenCode that does not offer steering: the handshake of the open
// session is the final word, where Describe goes by the version. Before the
// session is open the version is not known yet.
func (Backend) SendNowUnavailable(session worker.Session, _ worker.Descriptor) string {
	if open, ok := session.(*Session); ok && !open.canSteer {
		return noSteering
	}
	return ""
}
