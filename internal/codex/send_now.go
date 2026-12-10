package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// sendNow hands text to the running turn with the App Server's turn/steer
// (docs/send-now.md) and waits until Codex took it. Codex adds the text to
// the turn's pending input, which the turn reads before its next model call,
// also in the middle of its work. A turn that ended meanwhile no longer
// matches expectedTurnId, and Codex refuses the steer.
//
// It runs outside the goroutine that reads the turn's events, so its answer
// comes back through the reader (takeSteerAnswer), not through call.
func (s *Session) sendNow(ctx context.Context, turnID, text string) error {
	params, err := json.Marshal(map[string]any{
		"threadId": s.thread, "expectedTurnId": turnID,
		"input": []map[string]any{{"type": "text", "text": text, "text_elements": []any{}}},
	})
	if err != nil {
		return err
	}

	id := "send-now-" + strconv.FormatInt(s.steerID.Add(1), 10)
	answer := make(chan *rpcError, 1)
	s.steerMu.Lock()
	if s.steerAnswers == nil {
		s.steerAnswers = make(map[string]chan *rpcError)
	}
	s.steerAnswers[id] = answer
	s.steerMu.Unlock()
	defer func() {
		s.steerMu.Lock()
		delete(s.steerAnswers, id)
		s.steerMu.Unlock()
	}()

	raw, _ := json.Marshal(id)
	if err := s.send(message{ID: raw, Method: "turn/steer", Params: params}); err != nil {
		return fmt.Errorf("send the message to Codex: %w", err)
	}

	select {
	case refusal := <-answer:
		if refusal != nil {
			return fmt.Errorf("%w: Codex refused the message: %s", worker.ErrNoRunningTurn, refusal.Message)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-s.readDone:
		return errors.New("the Codex App Server ended before it took the message")
	}
}

// takeSteerAnswer passes the answer to a waiting sendNow and reports whether
// event was one.
func (s *Session) takeSteerAnswer(event message) bool {
	if event.Method != "" || event.ID == nil {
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

	answer <- event.Error
	return true
}
