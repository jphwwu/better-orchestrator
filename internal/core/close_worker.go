package core

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// ErrWorkerCloseRefused marks a close that a coordinating agent may not make.
// Its message names the reason.
var ErrWorkerCloseRefused = errors.New("worker close refused")

// closer says who closes a worker. The user closes any worker in any state. A
// coordinating agent closes only an idle worker of its own.
type closer struct {
	actor Sender
	// reason is recorded in the archive when the service closes a worker.
	reason string
	// ownerID is the calling conversation in the shared service.
	ownerID string
	// ownsService is set in a private session: its service holds no worker of
	// another conversation, and its workers carry no owner to compare.
	ownsService bool
	// idleOnly makes the user's close refuse a worker that has work, as a
	// coordinating agent's does. A bulk close sets it, so a worker that got a
	// request after the user chose it is skipped instead of cancelled.
	idleOnly bool
}

const stillCancelingReason = "worker is still canceling its work; use close --wait to wait for it"

// ErrWorkerCanceling marks a close that was refused only because the worker is
// still canceling its work. It is returned together with ErrWorkerCloseRefused.
var ErrWorkerCanceling = errors.New("worker is still canceling its work")

// cancelingRefusal is a close refusal whose reason keeps its own wording and
// still matches ErrWorkerCanceling.
type cancelingRefusal string

func (r cancelingRefusal) Error() string      { return string(r) }
func (cancelingRefusal) Is(target error) bool { return target == ErrWorkerCanceling }

// CancelingRefusal is the refusal to close a worker that is still canceling,
// with the reason as a service worded it.
func CancelingRefusal(reason string) error {
	return fmt.Errorf("%w: %w", ErrWorkerCloseRefused, cancelingRefusal(reason))
}

// IsWorkerCanceling reports that a close was refused only because the worker is
// still canceling its work.
func IsWorkerCanceling(err error) bool { return errors.Is(err, ErrWorkerCanceling) }

const restartHandingReason = "a restart is handing this worker's request to a new worker; wait for it"

// ErrWorkerRestarting marks a close that was refused because a restart is
// handing the worker's request to a new worker. It is returned together with
// ErrWorkerCloseRefused.
var ErrWorkerRestarting = errors.New("a restart is handing the worker over")

// restartingRefusal is a close refusal whose reason keeps its own wording and
// still matches ErrWorkerRestarting.
type restartingRefusal string

func (r restartingRefusal) Error() string      { return string(r) }
func (restartingRefusal) Is(target error) bool { return target == ErrWorkerRestarting }

// RestartingRefusal is the refusal to close a worker that a restart is
// handing over, with the reason as a service worded it.
func RestartingRefusal(reason string) error {
	return fmt.Errorf("%w: %w", ErrWorkerCloseRefused, restartingRefusal(reason))
}

// IsWorkerRestarting reports that a close was refused because a restart is
// handing the worker over; the close can succeed once the hand-over ends.
func IsWorkerRestarting(err error) bool { return errors.Is(err, ErrWorkerRestarting) }

// archiveHint tells where a closed worker went.
const archiveHint = "in the archive (TUI Ctrl+Y)"

// CloseResult is what a close answers: the worker, where it went and what
// became of its worktree.
type CloseResult struct {
	WorkerID string `json:"worker_id"`
	Name     string `json:"name"`
	Message  string `json:"message"`
	// WorktreeRemoved and BranchRemoved report confirmed removals.
	WorktreeRemoved bool `json:"worktree_removed,omitempty"`
	BranchRemoved   bool `json:"branch_removed,omitempty"`
	// IgnoredFilesRemoved lists the entries Git ignores that went with the
	// worktree, such as build output, collapsed to top-level names.
	IgnoredFilesRemoved []string `json:"ignored_files_removed,omitempty"`
	// WorktreeKept is why a writer's worktree and branch stayed.
	WorktreeKept string `json:"worktree_kept,omitempty"`
	// CleanupUnconfirmed explains an unknown outcome. When WorktreeRemoved
	// is true, only the branch is still unconfirmed.
	CleanupUnconfirmed string `json:"cleanup_unconfirmed,omitempty"`
}

func closeResult(run *workerRun) CloseResult {
	name := run.worker.DisplayName()
	id := run.worker.ID

	return CloseResult{WorkerID: id, Name: name, Message: fmt.Sprintf("Closed %s (%s), now %s", name, id, archiveHint)}
}

// CloseWorker closes a worker at the user's request, including any unfinished work.
func (s *Service) CloseWorker(ctx context.Context, workerID string) error {
	_, err := s.CloseWorkerResult(ctx, workerID, false)
	return err
}

// CloseWorkerResult closes a worker at the user's request and describes it.
// With idleOnly the worker must have no work, as for CloseIdleWorker.
func (s *Service) CloseWorkerResult(ctx context.Context, workerID string, idleOnly bool) (CloseResult, error) {
	return s.closeWorker(ctx, workerID, closer{actor: User, idleOnly: idleOnly})
}

// CloseIdleWorker closes a worker at the user's request only while it has no
// active or queued work, no pending approval and no pending question.
func (s *Service) CloseIdleWorker(ctx context.Context, workerID string) error {
	_, err := s.CloseWorkerResult(ctx, workerID, true)
	return err
}

// CloseOwnedWorker archives an idle worker for the conversation that owns it.
func (s *Service) CloseOwnedWorker(ctx context.Context, workerID, ownerID string) error {
	_, err := s.CloseOwnedWorkerResult(ctx, workerID, ownerID)
	return err
}

// CloseOwnedWorkerResult is CloseOwnedWorker that also describes the worker.
func (s *Service) CloseOwnedWorkerResult(ctx context.Context, workerID, ownerID string) (CloseResult, error) {
	return s.closeWorker(ctx, workerID, closer{actor: Coordinator, ownerID: ownerID})
}

// CloseSessionWorker archives an idle worker for the coordinating agent of a
// private session.
func (s *Service) CloseSessionWorker(ctx context.Context, workerID string) error {
	_, err := s.CloseSessionWorkerResult(ctx, workerID)
	return err
}

// CloseSessionWorkerResult is CloseSessionWorker that also describes the worker.
func (s *Service) CloseSessionWorkerResult(ctx context.Context, workerID string) (CloseResult, error) {
	return s.closeWorker(ctx, workerID, closer{actor: Coordinator, ownsService: true})
}

func (s *Service) closeWorker(ctx context.Context, workerID string, by closer) (CloseResult, error) {
	if err := ctx.Err(); err != nil {
		return CloseResult{}, err
	}
	run, stopped, result, err := s.beginWorkerClose(workerID, by)
	if stopped == nil {
		return result, err
	}

	select {
	case <-stopped:
		if err != nil {
			return result, err
		}
		return s.removeClosedWorktree(ctx, run, result), nil
	case <-ctx.Done():
		return result, errors.Join(err, ctx.Err())
	}
}

func (s *Service) beginWorkerClose(workerID string, by closer) (*workerRun, <-chan struct{}, CloseResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	run, err := s.workerLocked(workerID)
	if err != nil {
		return nil, nil, CloseResult{}, err
	}
	// The checks share the lock with the close, so no request can arrive between them.
	if reason := s.closeRefusalLocked(run, by); reason != "" {
		switch reason {
		case stillCancelingReason:
			return nil, nil, CloseResult{}, CancelingRefusal(reason)
		case restartHandingReason:
			return nil, nil, CloseResult{}, RestartingRefusal(reason)
		}
		return nil, nil, CloseResult{}, fmt.Errorf("%w: %s", ErrWorkerCloseRefused, reason)
	}
	result := closeResult(run)
	if run.worker.Closed {
		return run, run.loopDoneLocked(), result, nil
	}
	if err := s.context.Err(); err != nil {
		return nil, nil, CloseResult{}, err
	}

	stopped, err := s.closeWorkerLocked(run, by)
	return run, stopped, result, err
}

func (s *Service) closeWorkerLocked(run *workerRun, by closer) (<-chan struct{}, error) {
	// Persist the transition before stopping work so recovery honors the close.
	worker := run.worker
	worker.Closed = true
	worker.ClosedAt = time.Now()
	worker.ClosedBy = by.actor
	worker.CloseReason = by.reason
	if err := s.saveWorker(run, worker); err != nil {
		return nil, fmt.Errorf("record worker closure: %w", err)
	}

	if by.actor == ServiceActor {
		s.autoClosed = append(s.autoClosed, worker.ID)
	}
	s.notifyDeliveryLocked()
	_, err := s.cancelLocked(run, closeCancelSource(run, by), false)
	var background sync.WaitGroup
	if run.hasStopped() && worker.DiffBase != nil {
		// No request loop runs for this worker to remove its diff snapshot.
		s.active.Add(1)
		background.Add(1)
		go func() {
			defer s.active.Done()
			defer background.Done()
			s.removeDiffSnapshot(worker)
		}()
	}
	if run.hasStopped() && len(worker.ownedSessions()) != 0 {
		// No request loop runs for this worker to retire its stored sessions.
		// The removal may have to launch the runtime, so it continues in the
		// background and the close returns at once. Shutdown waits for it, and
		// the sessions it cannot remove stay on record for the retry after a
		// restart.
		s.active.Add(1)
		background.Add(1)
		go func() {
			defer s.active.Done()
			defer background.Done()
			s.deleteClosedWorkerSessions(run, nil)
		}()
	}
	if run.hasStopped() {
		// The close itself does not wait for this work, but the removal of a
		// worktree does: removing the sessions may launch the runtime in it.
		done := make(chan struct{})
		run.cleanupDone = done
		go func() {
			background.Wait()
			close(done)
		}()
	}
	select {
	case run.wake <- struct{}{}:
	default:
	}

	return run.loopDoneLocked(), err
}

// loopDoneLocked returns a channel that closes once the worker's request loop
// has ended. A worker restored after a restart has no request loop.
func (run *workerRun) loopDoneLocked() <-chan struct{} {
	if run.stopped != nil {
		return run.stopped
	}

	done := make(chan struct{})
	close(done)
	return done
}

// closeRefusalLocked returns why by may not close the worker, or "". A worker
// that is already closed is refused only to a conversation that does not own it.
func (s *Service) closeRefusalLocked(run *workerRun, by closer) string {
	if run.restarting != nil {
		// The restart closes the worker itself once the new one started.
		return restartHandingReason
	}
	if by.actor == User && !by.idleOnly {
		return ""
	}
	caller := workerCaller{ownerID: by.ownerID, allWorkers: by.ownsService || by.actor == User}
	if reason := caller.refusal(run.worker.OwnerID, closeWorkerAction); reason != "" {
		return reason
	}
	if run.worker.Closed {
		return ""
	}
	return s.busyReasonLocked(run)
}

// busyReasonLocked returns what the worker still has to do, or "" when it is idle.
func (s *Service) busyReasonLocked(run *workerRun) string {
	const useCancel = "; use cancel to stop its work"

	for _, pending := range s.pendingApprovals {
		if pending.worker == run {
			return "worker has a pending approval" + useCancel
		}
	}
	for _, pending := range s.pendingQuestions {
		if pending.worker == run {
			return "worker has a pending question" + useCancel
		}
	}

	switch {
	case len(run.queue) != 0:
		return "worker has a queued request" + useCancel
	case run.worker.Status == canceling:
		return stillCancelingReason
	case run.worker.Status != ready:
		return "worker is " + run.worker.Status + useCancel
	case run.active != nil || run.worker.StartupPending:
		return "worker has an active request" + useCancel
	}

	if s.inCorrectionLoopLocked(run) {
		return "worker belongs to an active correction loop" + useCancel
	}
	return ""
}

// inCorrectionLoopLocked reports whether the worker's latest request belongs
// to an active correction loop, whose next round would send the worker a
// request, also while the worker itself is ready, as in a correction hold.
func (s *Service) inCorrectionLoopLocked(run *workerRun) bool {
	latest := s.requests[run.worker.LatestRequestID]
	return latest != nil && s.activeCorrectionLocked(latest.request) != nil
}

func (run *workerRun) hasStopped() bool {
	if run.stopped == nil {
		return true
	}

	select {
	case <-run.stopped:
		return true
	default:
		return false
	}
}
