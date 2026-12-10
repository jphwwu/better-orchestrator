package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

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
	id := "send-now-" + strconv.FormatInt(s.steerID.Add(1), 10)
	answer := make(chan message, 1)
	s.steerMu.Lock()
	if s.steerAnswers == nil {
		s.steerAnswers = make(map[string]chan message)
	}
	s.steerAnswers[id] = answer
	s.steerMu.Unlock()
	defer func() {
		s.steerMu.Lock()
		delete(s.steerAnswers, id)
		s.steerMu.Unlock()
	}()

	raw, _ := json.Marshal(id)
	params := object{"sessionId": s.sessionID, "prompt": []object{{"type": "text", "text": text}}}
	if err := s.send(ctx, message{ID: raw, Method: steeringMethod, Params: marshal(params)}); err != nil {
		return fmt.Errorf("send the message to OpenCode: %w", err)
	}

	select {
	case event := <-answer:
		if event.Error != nil {
			return fmt.Errorf("OpenCode refused the message (ACP code %d)", event.Error.Code)
		}
		var result struct {
			Outcome string `json:"outcome"`
		}
		if json.Unmarshal(event.Result, &result) != nil {
			return errors.New("OpenCode returned an invalid " + steeringMethod + " response")
		}
		switch result.Outcome {
		case "injected":
			return nil
		case "promptRequired":
			return worker.ErrNoRunningTurn
		default:
			return fmt.Errorf("OpenCode answered the message with outcome %q", result.Outcome)
		}
	case <-ctx.Done():
		return ctx.Err()
	case <-s.stopped:
		return errors.New("OpenCode ended before it took the message")
	}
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

	s.steerMu.Lock()
	answer, waiting := s.steerAnswers[id]
	s.steerMu.Unlock()
	if !waiting {
		return false
	}

	var result struct {
		Outcome string `json:"outcome"`
	}
	if event.Error == nil && json.Unmarshal(event.Result, &result) == nil && result.Outcome == "injected" {
		s.injectedUnseen.Store(true)
	}
	answer <- event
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
// is of an OpenCode that does not offer steering. Before the session is
// open the version is not known yet.
func (Backend) SendNowUnavailable(session worker.Session, _ worker.Descriptor) string {
	if open, ok := session.(*Session); ok && !open.canSteer {
		return noSteering
	}
	return ""
}
