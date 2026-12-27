package codex

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jphwwu/better-orchestrator/internal/redact"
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

	written := false
	refusal, err := s.sentNow.Call(ctx, s.readDone, func(id string) error {
		raw, _ := json.Marshal(id)
		if err := s.send(message{ID: raw, Method: "turn/steer", Params: params}); err != nil {
			return fmt.Errorf("send the message to Codex: %w", err)
		}
		written = true
		return nil
	})
	switch {
	case err != nil && written:
		// The message left: whether Codex or the wait ended first, the turn
		// may have taken it.
		return fmt.Errorf("%w: %w", worker.ErrDeliveryUnconfirmed, err)
	case err != nil:
		return err
	case refusal != nil:
		return worker.NoRunningTurn("Codex refused the message: " + redact.New(s.credentials).Text(refusal.Message))
	default:
		return nil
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

	return s.sentNow.Answer(id, event.Error)
}
