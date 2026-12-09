package core

import (
	"errors"
	"fmt"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type CancelResult struct {
	WorkerID   string   `json:"worker_id"`
	RequestIDs []string `json:"canceled_request_ids"`
}

const (
	canceling = "canceling"
	canceled  = "canceled"
)

// Cancel stops a worker's work at the user's request in the TUI. The user may
// cancel any worker.
func (s *Service) Cancel(workerID string) (CancelResult, error) {
	return s.cancel(workerID, CancelSource{Source: CancelFromTUI, Action: cancelAction}, nil)
}

// CancelOwnedWorker stops a worker's work for a coordinating agent of the
// shared service. It refuses a worker that another conversation owns, also
// to a caller without a conversation; an unowned worker, such as one an
// older CLI started, is anyone's to cancel.
func (s *Service) CancelOwnedWorker(workerID string, owner WorkerOwner) (CancelResult, error) {
	owner = owner.normalized()
	source := CancelSource{Source: CancelFromCoordinator, Action: cancelAction, OwnerID: owner.OwnerID, OwnerLabel: owner.OwnerLabel}
	return s.cancel(workerID, source, func(run *workerRun) string {
		switch {
		case run.worker.OwnerID == "" || run.worker.OwnerID == owner.OwnerID:
			return ""
		case owner.OwnerID == "":
			return "worker belongs to a conversation; cancel it from that conversation or in the TUI"
		default:
			return "worker belongs to another conversation"
		}
	})
}

// CancelSessionWorker stops a worker's work for the coordinating agent of a
// private session, whose service holds only its own workers.
func (s *Service) CancelSessionWorker(workerID string) (CancelResult, error) {
	return s.cancel(workerID, CancelSource{Source: CancelFromCoordinator, Action: cancelAction}, nil)
}

func (s *Service) cancel(workerID string, source CancelSource, refusal func(*workerRun) string) (CancelResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, run := range s.workers {
		if run.worker.ID != workerID {
			continue
		}
		// The check shares the lock with the cancel.
		if refusal != nil {
			if reason := refusal(run); reason != "" {
				return CancelResult{}, fmt.Errorf("%w: %s", ErrWorkerCancelRefused, reason)
			}
		}
		return s.cancelLocked(run, source)
	}

	return CancelResult{}, ErrWorkerNotFound
}

func (s *Service) cancelLocked(run *workerRun, source CancelSource) (CancelResult, error) {
	result := CancelResult{WorkerID: run.worker.ID, RequestIDs: []string{}}
	var persistenceError error
	if latest := s.requests[run.worker.LatestRequestID]; latest != nil && !latest.request.Review.verifies(latest.request.RequestID) {
		if root := s.activeCorrectionLocked(latest.request); root != nil {
			persistenceError = s.stopCorrectionLocked(root, canceled)
		}
	}

	if request := run.active; request != nil {
		persistenceError = errors.Join(persistenceError, s.cancelActiveLocked(run, source))
		result.RequestIDs = append(result.RequestIDs, request.request.RequestID)
	} else if len(run.queue) > 0 {
		run.worker.Status = ready
		run.worker.LatestActivity = "Queued requests canceled"
	}

	for _, request := range run.queue {
		request.request.Status = canceled
		request.recordCancel(source)
		if err := s.persist(run.worker, request.request); err != nil {
			persistenceError = errors.Join(persistenceError, fmt.Errorf("record canceled request %s: %w", request.request.RequestID, err))
		}

		s.finishRequestLocked(request)
		result.RequestIDs = append(result.RequestIDs, request.request.RequestID)
	}

	run.queue = nil
	return result, persistenceError
}

// cancelActiveLocked stops the active request and records who stopped it
// before the runtime has stopped, so a restart in between keeps the source.
func (s *Service) cancelActiveLocked(run *workerRun, source CancelSource) error {
	request := run.active
	if request.isCanceled() {
		return nil
	}
	request.cancel()
	request.request.Status = canceling
	for id, approval := range s.pendingApprovals {
		if approval.request == request {
			s.finishApproval(id, approval, canceled)
		}
	}
	s.expireQuestionsLocked(request)
	run.worker.Status = canceling
	run.worker.LatestActivity = "Stopping request"
	request.recordCancel(source)
	if err := s.persist(run.worker, request.request); err != nil {
		return fmt.Errorf("record canceled request %s: %w", request.request.RequestID, err)
	}
	return nil
}

func (s *Service) finishTurn(run *workerRun, request *requestRun, session worker.Session, reply string, err error) bool {
	if session.Reusable() && !request.isCanceled() {
		revision := s.captureFinish(run, request, err)
		s.mu.Lock()
		if !request.isCanceled() && session.Reusable() {
			s.completeLocked(run, request, reply, err, revision)
			s.mu.Unlock()
			return true
		}
		s.mu.Unlock()
	}

	// Keep this request active until the runtime has stopped background work.
	var cleanupError error
	if request.isCanceled() {
		cleanupError = session.StopBackgroundTerminals()
	}
	reusable := session.Reusable()
	if !reusable {
		session.Close()
	}

	revision := s.captureFinish(run, request, err)
	s.mu.Lock()
	defer s.mu.Unlock()

	if cleanupError != nil {
		warning := fmt.Errorf("unable to confirm termination of worker background terminals: %w", cleanupError)
		if err == nil {
			request.request.Error = warning.Error()
		} else {
			err = errors.Join(err, warning)
		}
	}
	s.completeLocked(run, request, reply, err, revision)
	return reusable
}

func (r *requestRun) isCanceled() bool {
	return r.cancelContext.Err() != nil
}
