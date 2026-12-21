package worker

import (
	"log"
	"sync"
)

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
	// confirmed says that the last EndWorkerProcesses confirmed the end, which
	// a session that was closed without one has not.
	confirmed bool
	release   func() error
}

// Ended records the result of EndWorkerProcesses. A confirmed end after Close
// removes the evidence the closed session kept.
func (e *ProcessEvidence) Ended(err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.unconfirmed = err != nil
	e.confirmed = err == nil
	e.removeLocked()
}

// ReleaseOnConfirmedEnd registers the check that runs, once the session is
// closed and an EndWorkerProcesses has confirmed the end, before the evidence is
// removed: it removes the record that names the session's processes for a later
// service, and only if its own evidence shows that nothing of the session runs
// now, whatever the last sweep confirmed and spared. A check that fails keeps
// the record and the evidence, and the next confirmed end runs it again. A
// session that was closed without a confirmed end keeps its record, so that the
// next service settles it.
func (e *ProcessEvidence) ReleaseOnConfirmedEnd(release func() error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.release = release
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
	if !e.closed || e.unconfirmed {
		return
	}
	if e.confirmed && e.release != nil {
		// Before the directories go: the evidence of the check may need them.
		if err := e.release(); err != nil {
			// Nothing else tells it before the next service start finds the
			// record and holds the worktree.
			log.Printf("the record of a closed session's processes stays: %v", err)
			e.unconfirmed, e.confirmed = true, false
			return
		}
		e.release = nil
	}
	if e.remove != nil {
		remove := e.remove
		e.remove = nil
		remove()
	}
}
