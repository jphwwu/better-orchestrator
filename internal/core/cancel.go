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

func (s *Service) Cancel(workerID string) (CancelResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, run := range s.workers {
		if run.worker.ID == workerID {
			return s.cancelLocked(run)
		}
	}

	return CancelResult{}, ErrWorkerNotFound
}

func (s *Service) cancelLocked(run *workerRun) (CancelResult, error) {
	result := CancelResult{WorkerID: run.worker.ID, RequestIDs: []string{}}
	var persistenceError error
	if latest := s.requests[run.worker.LatestRequestID]; latest != nil && !latest.request.Review.verifies(latest.request.RequestID) {
		if root := s.activeCorrectionLocked(latest.request); root != nil {
			persistenceError = s.stopCorrectionLocked(root, canceled)
		}
	}

	if request := run.active; request != nil {
		s.cancelActiveLocked(run)
		result.RequestIDs = append(result.RequestIDs, request.request.RequestID)
	} else if len(run.queue) > 0 {
		run.worker.Status = ready
		run.worker.LatestActivity = "Queued requests canceled"
	}

	for _, request := range run.queue {
		request.request.Status = canceled
		if err := s.persist(run.worker, request.request); err != nil {
			persistenceError = errors.Join(persistenceError, fmt.Errorf("record canceled request %s: %w", request.request.RequestID, err))
		}

		s.finishRequestLocked(request)
		result.RequestIDs = append(result.RequestIDs, request.request.RequestID)
	}

	run.queue = nil
	return result, persistenceError
}

func (s *Service) cancelActiveLocked(run *workerRun) {
	request := run.active
	if request.isCanceled() {
		return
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
