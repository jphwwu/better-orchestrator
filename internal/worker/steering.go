package worker

import (
	"context"
	"errors"
	"sync"
)

// ErrNoRunningTurn reports that a message meant for the running turn found
// none: the turn has not started yet, or it has already ended.
var ErrNoRunningTurn = errors.New("no running turn")

// NoRunningTurnError is ErrNoRunningTurn with the runtime's own reason.
type NoRunningTurnError struct {
	Reason string
}

func (e *NoRunningTurnError) Error() string { return ErrNoRunningTurn.Error() + ": " + e.Reason }

func (e *NoRunningTurnError) Is(target error) bool { return target == ErrNoRunningTurn }

// NoRunningTurn returns ErrNoRunningTurn with the runtime's reason.
func NoRunningTurn(reason string) error { return &NoRunningTurnError{Reason: reason} }

// ErrDeliveryUnconfirmed reports that a message meant for the running turn
// left for the runtime, but the runtime did not confirm that the turn took
// it: it may or may not have.
var ErrDeliveryUnconfirmed = errors.New("the runtime did not confirm the message")

// Steering carries messages into a request's running turn (delivery now). The
// core creates one for each request and hands it to the backend in
// Request.Steering. While the turn can take a message, the backend attaches
// its delivery; a backend whose session never can says why with Unsupported.
// A nil Steering takes no messages and reports nothing.
//
// A runtime can confirm a message after Send gave up on it. The backend then
// reports it with ConfirmLate, and the core records the message once, marked
// confirmed late, as long as the request runs (OnLateConfirmation).
type Steering struct {
	mu          sync.Mutex
	deliver     func(ctx context.Context, text string) error
	attachments int
	unsupported string
	confirmLate func(text string)
}

// OnLateConfirmation makes confirm what receives the messages the runtime
// confirms after Send gave up on them.
func (s *Steering) OnLateConfirmation(confirm func(text string)) {
	if s == nil {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.confirmLate = confirm
}

// ConfirmLate reports that the running turn took text after the delivery
// that Send ran for it returned ErrDeliveryUnconfirmed or gave up at the
// deadline. A backend reports each such message at most once, before its
// Run returns.
func (s *Steering) ConfirmLate(text string) {
	if s == nil {
		return
	}

	s.mu.Lock()
	confirm := s.confirmLate
	s.mu.Unlock()
	if confirm != nil {
		confirm(text)
	}
}

// Attach makes deliver the way messages reach the running turn until the
// returned detach runs. deliver hands text to the runtime and returns nil
// once the runtime confirmed that the turn took it; it returns
// ErrNoRunningTurn when the turn ended meanwhile, and ErrDeliveryUnconfirmed
// when the message left but no confirmation came. It may run on any
// goroutine, also after detach.
func (s *Steering) Attach(deliver func(ctx context.Context, text string) error) (detach func()) {
	if s == nil {
		return func() {}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.attachments++
	attachment := s.attachments
	s.deliver = deliver
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.attachments == attachment {
			s.deliver = nil
		}
	}
}

// Unsupported records why the worker's session cannot take a message while a
// turn runs.
func (s *Steering) Unsupported(reason string) {
	if s == nil {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.unsupported = reason
}

// Unavailable returns why the session cannot take a message while a turn
// runs, or "" when it can or has not said yet.
func (s *Steering) Unavailable() string {
	if s == nil {
		return ""
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	return s.unsupported
}

// Send hands text to the running turn. It returns ErrNoRunningTurn when no
// delivery is attached.
func (s *Steering) Send(ctx context.Context, text string) error {
	if s == nil {
		return ErrNoRunningTurn
	}

	s.mu.Lock()
	deliver := s.deliver
	s.mu.Unlock()
	if deliver == nil {
		return ErrNoRunningTurn
	}

	return deliver(ctx, text)
}
