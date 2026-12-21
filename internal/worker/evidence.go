package worker

import "sync"

// ProcessEvidence keeps what a session needs to prove that its worker's
// processes ended, such as the directories its sandbox is marked by, for as long
// as the last EndWorkerProcesses could not confirm it. Close then must not
// remove them: a later EndWorkerProcesses, through the handle that is closed,
// could not tell anything without them, and the worktree would stay held for
// good. The zero value is ready to use.
type ProcessEvidence struct {
	mu          sync.Mutex
	unconfirmed bool
	closed      bool
	remove      func()
}

// Ended records the result of EndWorkerProcesses. A confirmed end after Close
// removes the evidence the closed session kept.
func (e *ProcessEvidence) Ended(err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.unconfirmed = err != nil
	e.removeLocked()
}

// Close removes the evidence now, or as soon as an end is confirmed when the
// last one was not. It runs remove at most once; a second call changes nothing.
func (e *ProcessEvidence) Close(remove func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return
	}
	e.closed, e.remove = true, remove
	e.removeLocked()
}

// Closed reports whether Close was called.
func (e *ProcessEvidence) Closed() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.closed
}

func (e *ProcessEvidence) removeLocked() {
	if e.closed && !e.unconfirmed && e.remove != nil {
		remove := e.remove
		e.remove = nil
		remove()
	}
}
