package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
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

func (s *Service) WaitAnyStatus(ctx context.Context, owner string) ([]RequestStatus, error) {
	if owner == "" {
		return nil, ErrNoConversation
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := s.context.Err(); err != nil {
			return nil, err
		}

		pending, ownsWorker := s.pendingDeliveriesLocked(owner)
		if len(pending) != 0 {
			return s.deliverLocked(pending)
		}
		if !ownsWorker {
			return nil, ErrNoOwnedWorkers
		}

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
}

type pendingDelivery struct {
	worker  *Worker
	request *Request
}

func (s *Service) pendingDeliveriesLocked(owner string) ([]pendingDelivery, bool) {
	var pending []pendingDelivery
	var ownsWorker bool
	for _, run := range s.workers {
		if run.worker.OwnerID != owner {
			continue
		}

		ownsWorker = ownsWorker || !run.worker.Closed || run.active != nil
		for _, id := range run.worker.RequestIDs {
			request := &s.requests[id].request
			if request.finished() && !request.delivered {
				pending = append(pending, pendingDelivery{&run.worker, request})
			}
		}
	}
	for _, worker := range s.failedStarts {
		if worker.OwnerID != owner {
			continue
		}

		request := &s.requests[worker.LatestRequestID].request
		if !request.delivered {
			pending = append(pending, pendingDelivery{&worker, request})
		}
	}

	return pending, ownsWorker
}

func (s *Service) deliverLocked(pending []pendingDelivery) ([]RequestStatus, error) {
	slices.SortFunc(pending, func(a, b pendingDelivery) int {
		if workers := cmp.Compare(a.worker.ID, b.worker.ID); workers != 0 {
			return workers
		}
		return cmp.Compare(a.request.Sequence, b.request.Sequence)
	})

	results := make([]RequestStatus, 0, len(pending))
	for _, delivery := range pending {
		if err := s.recordDeliveryLocked(*delivery.worker, delivery.request); err != nil {
			// Return results already committed. A later wait can retry the rest.
			if len(results) != 0 {
				return results, nil
			}
			return nil, err
		}

		status := RequestStatus{
			Request: s.resultLocked(*delivery.request),
		}
		if worker, err := s.workerLocked(delivery.worker.ID); err == nil {
			status.RequestWorkerStatus = s.requestWorkerStatusLocked(worker, s.requests[delivery.request.RequestID])
		} else {
			status.RequestWorkerStatus = delivery.worker.failedStartStatus()
		}

		results = append(results, status)
	}
	return results, nil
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
