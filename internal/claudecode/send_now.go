package claudecode

import (
	"context"
	"errors"
	"fmt"
	"time"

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

// pendingSendNow holds the delivery's decision under the stream lock.
type pendingSendNow struct {
	message  worker.SteeringMessage
	replayed chan struct{}
	gaveUp   bool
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
func (s *controlStream) sendNow(ctx context.Context, message worker.SteeringMessage) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	pending, err := s.writeSentNow(ctx, message)
	if err != nil {
		return err
	}

	var why error
	select {
	case <-pending.replayed:
		return nil
	case <-ctx.Done():
		why = fmt.Errorf("Claude Code did not echo the message: %w", ctx.Err())
	case <-s.context.Done():
		why = errTurnEndedBeforeEcho
	case <-s.readDone:
		why = errTurnEndedBeforeEcho
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-pending.replayed:
		// The echo won the lock even though both channels were ready.
		return nil
	default:
		pending.gaveUp = true
		return fmt.Errorf("%w: %w", worker.ErrDeliveryUnconfirmed, why)
	}
}

var errTurnEndedBeforeEcho = errors.New("the Claude Code turn ended before it echoed the message")

// writeSentNow writes the message and returns it registered as waiting for
// its echo (sentNowReplayed).
func (s *controlStream) writeSentNow(ctx context.Context, message worker.SteeringMessage) (*pendingSendNow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.turnEnded || s.context.Err() != nil {
		return nil, worker.ErrNoRunningTurn
	}

	id := newSessionID()
	if err := s.writeBefore(ctx, map[string]any{
		"type": "user", "uuid": id, "parent_tool_use_id": nil, "client_composed": true,
		"message": map[string]string{"role": "user", "content": message.Text},
	}); err != nil {
		return nil, err
	}
	if s.sentNow == nil {
		s.sentNow = make(map[string]*pendingSendNow)
	}
	pending := &pendingSendNow{message: message, replayed: make(chan struct{})}
	s.sentNow[id] = pending
	return pending, nil
}

// sentNowReplayed records that Claude Code took the message with this uuid.
func (s *controlStream) sentNowReplayed(id string, steering *worker.Steering) {
	s.mu.Lock()
	pending := s.sentNow[id]
	delete(s.sentNow, id)
	if pending == nil || s.context.Err() != nil {
		s.mu.Unlock()
		return
	}
	late := pending.gaveUp
	if !late {
		close(pending.replayed)
	}
	s.mu.Unlock()

	// Resolving an approval takes the service lock before the stream lock.
	// Report the echo without the stream lock, on the reader's goroutine,
	// so it is recorded before Run can return.
	if late {
		steering.ConfirmLate(pending.message)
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

// finishRead wakes senders whose echo never reached the reader.
func (s *controlStream) finishRead() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.turnEnded = true
	clear(s.sentNow)
	close(s.readDone)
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
func (b Backend) SendNowUnavailable(_ worker.Session, d worker.Descriptor) string {
	return b.Describe("", d.Role, worker.Host{StateDirectories: d.StateDirectories}).SendNow.Refusal()
}
