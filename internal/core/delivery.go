package core

import (
	"context"
	"errors"
	"fmt"
)

var (
	ErrNoConversation = errors.New("wait --any requires one conversation ID (CODEX_THREAD_ID or CLAUDE_CODE_SESSION_ID). For nested agents, unset the parent's ID")
	ErrNoOwnedWorkers = errors.New("this conversation owns no workers in the shared service")
)

// questionStatusLocked returns the request's pending questions that include
// selects, as a wait returns them, without confirming them.
func (s *Service) questionStatusLocked(run *workerRun, request *requestRun, include func(string, pendingQuestion) bool) (RequestStatus, bool) {
	var questions []Question
	for _, question := range request.request.Questions {
		if pending, exists := s.pendingQuestions[question.ID]; exists && include(question.ID, pending) {
			questions = append(questions, question)
		}
	}
	if len(questions) == 0 {
		return RequestStatus{}, false
	}

	result := s.resultLocked(request.request)
	result.Questions = questions

	return RequestStatus{
		Request: result, RequestWorkerStatus: s.requestWorkerStatusLocked(run, request), AwaitingAnswer: true,
	}, true
}

func (s *Service) waitContextError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.context.Err()
}

func (s *Service) waitForDeliveryChangeLocked(ctx context.Context) {
	if s.deliveryChanged == nil {
		s.deliveryChanged = make(chan struct{})
	}
	changed := s.deliveryChanged
	s.mu.Unlock()
	select {
	case <-changed:
	case <-ctx.Done():
	case <-s.context.Done():
	}
	s.mu.Lock()
}

type pendingDelivery struct {
	worker  *Worker
	request *Request
}

// pendingDeliveriesInLocked returns the finished, undelivered requests of
// the workers in, whether one of them is open and whether there is any
// (covered), closed workers and failed starts included.
func (s *Service) pendingDeliveriesInLocked(in func(Worker) bool) (pending []pendingDelivery, ownsWorker, covered bool) {
	for _, run := range s.workers {
		if !in(run.worker) {
			continue
		}

		covered = true
		ownsWorker = ownsWorker || !run.worker.Closed || run.active != nil
		for _, id := range run.worker.RequestIDs {
			queued := s.requests[id]
			request := &queued.request
			if request.finished() && !request.delivered && !queued.restartPending() {
				pending = append(pending, pendingDelivery{&run.worker, request})
			}
		}
	}
	for _, worker := range s.failedStarts {
		if !in(worker) {
			continue
		}

		covered = true
		request := &s.requests[worker.LatestRequestID].request
		if !request.delivered {
			pending = append(pending, pendingDelivery{&worker, request})
		}
	}

	return pending, ownsWorker, covered
}

func (s *Service) deliveryStatusLocked(delivery pendingDelivery) RequestStatus {
	status := RequestStatus{
		Request: s.resultLocked(*delivery.request),
	}
	if worker, err := s.workerLocked(delivery.worker.ID); err == nil {
		status.RequestWorkerStatus = s.requestWorkerStatusLocked(worker, s.requests[delivery.request.RequestID])
	} else {
		status.RequestWorkerStatus = delivery.worker.failedStartStatus()
	}
	return status
}

func (s *Service) recordDeliveryLocked(worker Worker, request *Request) error {
	if request.delivered || !request.finished() {
		return nil
	}

	delivered := *request
	delivered.delivered = true
	if err := s.persist(worker, delivered); err != nil {
		return fmt.Errorf("record delivery of request %s: %w", request.RequestID, err)
	}

	request.delivered = true
	return nil
}

func (r Request) finished() bool {
	return RequestFinished(r.Status)
}

// RequestFinished reports whether a request status is terminal.
func RequestFinished(status string) bool {
	switch status {
	case completed, failed, canceled, interrupted:
		return true
	default:
		return false
	}
}

func (s *Service) finishRequestLocked(request *requestRun) {
	close(request.done)
	s.notifyDeliveryLocked()
}

func (s *Service) notifyDeliveryLocked() {
	if s.deliveryChanged != nil {
		close(s.deliveryChanged)
		s.deliveryChanged = nil
	}
}
