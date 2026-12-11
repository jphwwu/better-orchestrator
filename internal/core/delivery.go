package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

var (
	ErrNoConversation = errors.New("wait --any requires one conversation ID (CODEX_THREAD_ID or CLAUDE_CODE_SESSION_ID). For nested agents, unset the parent's ID")
	ErrNoOwnedWorkers = errors.New("this conversation owns no workers in the shared service")
)

// WaitAny claims the finished, undelivered requests of the worker owner.
func (s *Service) WaitAny(ctx context.Context, owner string) ([]Request, error) {
	statuses, err := s.WaitAnyStatus(ctx, owner)
	if err != nil {
		return nil, err
	}

	results := make([]Request, 0, len(statuses))
	for _, status := range statuses {
		results = append(results, status.Request)
	}

	return results, nil
}

// WaitCoordinatorStatus returns the next pending question or the request's
// final status. A question wake leaves final reply delivery untouched.
func (s *Service) WaitCoordinatorStatus(ctx context.Context, requestID, owner string, private bool) (RequestStatus, error) {
	status, err := s.WaitRequests(ctx, []string{requestID}, owner, private, WaitOptions{})
	if errors.Is(err, ErrRequestNotFound) {
		err = ErrRequestNotFound
	}
	return status, err
}

func (s *Service) WaitAnyStatus(ctx context.Context, owner string) ([]RequestStatus, error) {
	return s.waitAnyStatus(ctx, owner, false, false)
}

func (s *Service) WaitAnyCoordinatorStatus(ctx context.Context, owner string) ([]RequestStatus, error) {
	return s.waitAnyStatus(ctx, owner, true, false)
}

// WaitAnyEvents is WaitAnyCoordinatorStatus that also returns the
// conversation's stalled requests, each stall episode once (stall.go).
func (s *Service) WaitAnyEvents(ctx context.Context, owner string) ([]RequestStatus, error) {
	return s.waitAnyStatus(ctx, owner, true, true)
}

func (s *Service) waitAnyStatus(ctx context.Context, owner string, includeQuestions, includeStalls bool) ([]RequestStatus, error) {
	if owner == "" {
		return nil, ErrNoConversation
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	seen := make(map[*requestRun]int)
	if includeStalls {
		for _, run := range s.workers {
			if run.worker.OwnerID == owner && run.active != nil {
				seen[run.active] = run.active.stallConfirmed[owner]
			}
		}
	}
	for {
		if err := s.waitContextError(ctx); err != nil {
			return nil, err
		}

		pending, ownsWorker := s.pendingDeliveriesLocked(owner)
		// A request in a confirming client's unconfirmed bundle reaches the
		// owner through that bundle.
		pending = slices.DeleteFunc(pending, func(delivery pendingDelivery) bool {
			return s.inUnconfirmedBundleLocked(owner, func(e ackEntries) bool { return e.hasResult(delivery.request.RequestID) })
		})
		var results []RequestStatus
		if len(pending) != 0 {
			var err error
			results, err = s.deliverLocked(pending)
			if err != nil {
				return nil, err
			}
		}

		if includeQuestions {
			for _, run := range s.workers {
				if run.worker.OwnerID == owner && run.active != nil {
					if status, found := s.questionWaitStatusLocked(run, run.active, owner); found {
						results = append(results, status)
					}
				}
			}
		}
		var wake time.Duration
		if includeStalls {
			var stalled []RequestStatus
			stalled, wake = s.stalledWaitAnyLocked(owner, seen)
			results = append(results, stalled...)
		}
		if len(results) != 0 {
			return results, nil
		}
		if !ownsWorker {
			return nil, ErrNoOwnedWorkers
		}

		s.waitForDeliveryChangeOrLocked(ctx, wake)
	}
}

// questionWaitStatusLocked returns the request's pending questions that the
// owner has not confirmed and confirms them: the return to a client that does
// not confirm counts as confirmed for that owner.
func (s *Service) questionWaitStatusLocked(run *workerRun, request *requestRun, owner string) (RequestStatus, bool) {
	status, found := s.questionStatusLocked(run, request, func(_ string, pending pendingQuestion) bool { return !pending.confirmedBy[owner] })
	for _, question := range status.Questions {
		s.pendingQuestions[question.ID].confirmedBy[owner] = true
	}
	return status, found
}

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

func (s *Service) pendingDeliveriesLocked(owner string) ([]pendingDelivery, bool) {
	pending, open, _ := s.pendingDeliveriesInLocked(func(w Worker) bool { return w.OwnerID == owner })
	return pending, open
}

// pendingDeliveriesInLocked returns the finished, undelivered requests of
// the workers in, and whether one of them is open and whether there is any,
// closed workers and failed starts included.
func (s *Service) pendingDeliveriesInLocked(in func(Worker) bool) ([]pendingDelivery, bool, bool) {
	var pending []pendingDelivery
	var ownsWorker, any bool
	for _, run := range s.workers {
		if !in(run.worker) {
			continue
		}

		any = true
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

		any = true
		request := &s.requests[worker.LatestRequestID].request
		if !request.delivered {
			pending = append(pending, pendingDelivery{&worker, request})
		}
	}

	return pending, ownsWorker, any
}

// deliverLocked delivers on send, for a client that does not confirm.
func (s *Service) deliverLocked(pending []pendingDelivery) ([]RequestStatus, error) {
	sortDeliveries(pending)

	results := make([]RequestStatus, 0, len(pending))
	for _, delivery := range pending {
		if err := s.recordDeliveryLocked(*delivery.worker, delivery.request); err != nil {
			// Return results already committed. A later wait can retry the rest.
			if len(results) != 0 {
				return results, nil
			}
			return nil, err
		}

		results = append(results, s.deliveryStatusLocked(delivery))
	}
	return results, nil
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
