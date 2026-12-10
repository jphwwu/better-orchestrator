package worker

import (
	"cmp"
	"context"
	"errors"
	"strconv"
	"sync"
)

// ErrAnswererEnded reports that the goroutine that reads a runtime's answers
// ended before the answer to a call came.
var ErrAnswererEnded = errors.New("the runtime ended before it answered")

// PendingCalls matches the answers that the goroutine reading a runtime's
// output receives to calls sent from other goroutines, by request ID. A
// backend uses it for a message sent into the running turn (delivery now),
// whose answer arrives among the turn's events. The zero value is ready to
// use.
type PendingCalls[Answer any] struct {
	// Prefix starts every call's ID; without it IDs start with "call-".
	Prefix string

	mu      sync.Mutex
	next    int64
	waiting map[string]chan Answer
}

// Call sends a call with a new ID and waits for its answer. It gives up when
// ctx ends (returning ctx.Err()), when ended closes (ErrAnswererEnded), or
// when send fails (its error). A nil ended never closes.
func (p *PendingCalls[Answer]) Call(ctx context.Context, ended <-chan struct{}, send func(id string) error) (Answer, error) {
	var none Answer
	if err := ctx.Err(); err != nil {
		return none, err
	}

	answer := make(chan Answer, 1)
	p.mu.Lock()
	p.next++
	id := cmp.Or(p.Prefix, "call-") + strconv.FormatInt(p.next, 10)
	if p.waiting == nil {
		p.waiting = make(map[string]chan Answer)
	}
	p.waiting[id] = answer
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.waiting, id)
		p.mu.Unlock()
	}()

	if err := send(id); err != nil {
		return none, err
	}

	select {
	case got := <-answer:
		return got, nil
	case <-ctx.Done():
		return none, ctx.Err()
	case <-ended:
		return none, ErrAnswererEnded
	}
}

// Answer passes answer to the call waiting for id and reports whether one
// was waiting. The reading goroutine hands every answer with an ID here
// first and handles it itself when no call takes it.
func (p *PendingCalls[Answer]) Answer(id string, answer Answer) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	waiting, ok := p.waiting[id]
	if !ok {
		return false
	}

	delete(p.waiting, id)
	waiting <- answer
	return true
}
