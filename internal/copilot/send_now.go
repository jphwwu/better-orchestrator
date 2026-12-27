package copilot

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// sentNow is a message sent now into the running request: a further
// session/prompt, which Copilot folds into the running turn (measured) or,
// when that turn has just ended, runs as a turn of its own in the same
// request. Its receipt is the user.message with its text.
type sentNow struct {
	// steered is the message as the core knows it, returned to it with a
	// late confirmation.
	steered worker.SteeringMessage
	// id is the ID of its session/prompt.
	id string
	// done closes once the message is decided: taken (err nil) or refused.
	done chan struct{}
	err  error
	// decided is set once done closed; gaveUp once the delivery returned
	// without a decision, so a user.message after that is a late
	// confirmation.
	decided bool
	gaveUp  bool
	// written is set right before its prompt is written; a cancel drops a
	// message that is not written yet.
	written bool
}

// sendNow hands the message to the running request as a further
// session/prompt and returns once Copilot reported its user.message. It
// refuses without writing once no prompt of the request is open or the
// request is canceled.
// The prompt's answer is not awaited here: run correlates it, and the
// request ends only after Copilot answered every prompt it wrote.
//
// Without the user.message by the deadline of ctx, or when the process or
// the request ends first, the message may or may not have been taken: it
// returns worker.ErrDeliveryUnconfirmed, and a user.message that still
// arrives is reported with Steering.ConfirmLate.
func (t *turn) sendNow(ctx context.Context, steered worker.SteeringMessage) error {
	message, err := t.writeSentNow(ctx, steered)
	if err != nil {
		return err
	}

	var why string
	select {
	case <-message.done:
		return message.err
	case <-ctx.Done():
		why = "Copilot CLI reported no user.message for it in time"
	case <-t.finished:
		why = "the request ended before Copilot CLI reported a user.message for it"
	case <-t.session.conn.exited:
		why = "the Copilot CLI process ended before it reported a user.message for it"
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	if message.decided {
		return message.err
	}
	message.gaveUp = true
	return fmt.Errorf("%w: %s", worker.ErrDeliveryUnconfirmed, why)
}

// beforeSentNowWrite runs between the registration of a message sent now
// and the write of its prompt; tests set it to cancel in that window.
var beforeSentNowWrite func()

// writeSentNow registers the prompt of a message sent now as open, under the
// lock that also decides when the request ends, so no prompt goes out after
// its last answer, and then writes it outside the lock: a write into a full
// input must not stop run from reading Copilot's output. Right before the
// write, under the connection's send lock, it checks the cancel again
// (written), so its prompt goes out before a session/cancel or not at all.
// A write that fails ends the process (sendWithin), and with it the
// request; Copilot reads whole lines only, so it took nothing.
//
// The turn's lock is taken inside the send lock, never the other way round.
func (t *turn) writeSentNow(ctx context.Context, steered worker.SteeringMessage) (*sentNow, error) {
	id := t.session.conn.newID()
	t.mu.Lock()
	switch {
	case t.canceled:
		t.mu.Unlock()
		return nil, errCanceling
	case t.ended || len(t.open) == 0:
		t.mu.Unlock()
		return nil, worker.NoRunningTurn("Copilot CLI answered every prompt of the request")
	case !t.session.conn.running():
		t.mu.Unlock()
		return nil, worker.NoRunningTurn("the Copilot CLI process ended")
	}
	message := &sentNow{steered: steered, id: string(id), done: make(chan struct{})}
	t.open[message.id] = true
	t.sentNow = append(t.sentNow, message)
	t.mu.Unlock()

	if beforeSentNowWrite != nil {
		beforeSentNowWrite()
	}
	err := t.session.conn.requestAs(ctx, id, "session/prompt", t.promptParams(steered.Text), func() error { return t.written(message) })
	if err != nil {
		t.mu.Lock()
		delete(t.open, message.id)
		t.sentNow = slices.DeleteFunc(t.sentNow, func(waiting *sentNow) bool { return waiting == message })
		canceled := t.canceled
		t.mu.Unlock()
		// A cancel ends the process too.
		if errors.Is(err, errCanceling) || canceled && errors.Is(err, errUnsent) {
			return nil, errCanceling
		}
		return nil, fmt.Errorf("send the message to the Copilot CLI: %w", err)
	}
	return message, nil
}

// errCanceling refuses a message sent now once session/cancel went out.
var errCanceling = worker.NoRunningTurn("the request is being canceled")

// written marks message as written, unless session/cancel went out since
// it was registered: cancel dropped it then, and it must not follow the
// cancel.
func (t *turn) written(message *sentNow) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.canceled {
		return errCanceling
	}
	message.written = true
	return nil
}

// userMessage takes a user.message: the first one with the request's own
// text is its prompt's, every other one confirms the oldest message sent now
// with its text. A message whose delivery gave up already is confirmed late.
func (t *turn) userMessage(text string) {
	t.mu.Lock()
	if !t.firstSeen && text == t.firstText {
		t.firstSeen = true
		t.mu.Unlock()
		return
	}
	var late *sentNow
	for index, message := range t.sentNow {
		if message.steered.Text != text {
			continue
		}
		t.sentNow = append(t.sentNow[:index:index], t.sentNow[index+1:]...)
		if message.gaveUp {
			late = message
		} else {
			message.decide(nil)
		}
		break
	}
	t.mu.Unlock()

	if late != nil {
		t.req.Steering.ConfirmLate(late.steered)
	}
}

// answeredPrompt decides a message sent now whose prompt Copilot refused
// with an error before it reported a user.message.
func (t *turn) answeredPrompt(id string, answer promptAnswer) {
	if answer.err == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for index, message := range t.sentNow {
		if message.id != id {
			continue
		}
		t.sentNow = append(t.sentNow[:index:index], t.sentNow[index+1:]...)
		if !message.gaveUp {
			message.decide(fmt.Errorf("the Copilot CLI refused the message: %w", t.session.imported.redactError(answer.err)))
		} else {
			log.Printf("Copilot CLI session %s: refused a message sent now whose outcome was reported unknown: %v", t.session.sessionID, t.session.imported.redactError(answer.err))
		}
		return
	}
}

// decide closes done with err; the caller holds the turn's lock.
func (m *sentNow) decide(err error) {
	if m.decided {
		return
	}
	m.decided, m.err = true, err
	close(m.done)
}
