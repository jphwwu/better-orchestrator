package claudecode

import (
	"context"
	"fmt"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// plainTextTask is why a session without the control stream cannot take a
// message mid-turn: Claude Code reads its task from standard input as plain
// text, which ends with the task.
const plainTextTask = "a Claude Code read-only worker without dependency caches reads its task as plain text, " +
	"so nothing can reach its running turn"

// refuseSendNow tells the core when this session cannot take a message
// while a turn runs.
func (s *Session) refuseSendNow(req worker.Request) {
	if !s.controlled() {
		req.Steering.Unsupported(plainTextTask)
	}
}

// sendNow writes text to Claude Code's stream-json input as a user message
// while the turn runs (docs/send-now.md). Without a priority Claude Code
// reads it in the same turn once the tool calls it runs finish; if the turn
// ends first, the message starts a new turn in the same process. The message
// carries a uuid, and --replay-user-messages echoes it once Claude Code took
// it (sentNowReplayed). Until then the turn's input stays open, so that a
// message the first turn missed still gets its turn. The write gives up at
// the deadline of ctx, and after a second at most, like every control write,
// so a Claude Code that stops reading never holds the stream.
//
// A written message is no confirmation: sendNow returns nil only with the
// echo. Without it by the deadline of ctx, or when the stream ends first,
// it returns ErrDeliveryUnconfirmed, and the turn still waits for the echo.
func (s *controlStream) sendNow(ctx context.Context, text string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	id, replayed, err := s.writeSentNow(ctx, text)
	if err != nil {
		return err
	}

	select {
	case <-replayed:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%w: Claude Code did not echo the message: %w", worker.ErrDeliveryUnconfirmed, ctx.Err())
	case <-s.context.Done():
		return fmt.Errorf("%w: the Claude Code turn ended before it echoed the message %s", worker.ErrDeliveryUnconfirmed, id)
	}
}

// writeSentNow writes the message and registers it as waiting for its echo,
// which closes replayed.
func (s *controlStream) writeSentNow(ctx context.Context, text string) (id string, replayed <-chan struct{}, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.turnEnded || s.context.Err() != nil {
		return "", nil, worker.ErrNoRunningTurn
	}

	id = newSessionID()
	if err := s.writeBefore(ctx, map[string]any{
		"type": "user", "uuid": id, "parent_tool_use_id": nil, "client_composed": true,
		"message": map[string]string{"role": "user", "content": text},
	}); err != nil {
		return "", nil, err
	}
	if s.sentNow == nil {
		s.sentNow = make(map[string]chan struct{})
	}
	echo := make(chan struct{})
	s.sentNow[id] = echo
	return id, echo, nil
}

// sentNowReplayed records that Claude Code took the message with this uuid.
func (s *controlStream) sentNowReplayed(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if echo, ok := s.sentNow[id]; ok {
		close(echo)
		delete(s.sentNow, id)
	}
}

// endTurn ends the turn at a result, unless a message sent now has not been
// taken yet: Claude Code then runs another turn for it, and endTurn returns
// false. Once it returns true, no message reaches the turn any more.
func (s *controlStream) endTurn() bool {
	s.mu.Lock()
	if len(s.sentNow) != 0 {
		s.mu.Unlock()
		return false
	}
	s.turnEnded = true
	s.mu.Unlock()

	s.close()
	return true
}

// writeBefore is write with the deadline of ctx when that comes before the
// usual second.
func (s *controlStream) writeBefore(ctx context.Context, value any) error {
	deadline := time.Now().Add(time.Second)
	if until, ok := ctx.Deadline(); ok && until.Before(deadline) {
		deadline = until
	}
	_ = s.input.SetWriteDeadline(deadline)
	if err := s.encoder.Encode(value); err != nil {
		return fmt.Errorf("write Claude Code control message: %w", err)
	}

	return nil
}

// SendNowUnavailable says before a turn runs that a read-only worker
// without dependency caches gets its task as plain text and cannot take a
// message mid-turn (refuseSendNow says the same once the session runs).
func (Backend) SendNowUnavailable(_ worker.Session, d worker.Descriptor) string {
	if d.Role != worker.Writing && len(sandbox.DependencyCaches(d.StateDirectories)) == 0 {
		return plainTextTask
	}
	return ""
}
