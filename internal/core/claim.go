package core

import "errors"

// ClaimWorker links an idle, unowned worker to the calling conversation
// without sending a new task or marking any reply as delivered.
func (s *Service) ClaimWorker(id string, owner WorkerOwner) (WorkerIdentity, error) {
	if owner.OwnerID == "" {
		return WorkerIdentity{}, errors.New("claim requires a conversation identity")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.context.Err(); err != nil {
		return WorkerIdentity{}, err
	}
	run, err := s.workerLocked(id)
	if err != nil {
		return WorkerIdentity{}, err
	}

	w := run.worker
	if w.Closed || w.StartupPending || run.active != nil || len(run.queue) != 0 || w.ReviewOf != "" {
		return WorkerIdentity{}, errors.New("claim requires an idle worker outside an independent review")
	}
	if w.OwnerID == owner.OwnerID {
		return w.displayIdentity(), nil
	}
	if w.OwnerID != "" {
		return WorkerIdentity{}, errors.New("worker already belongs to another conversation")
	}

	latest := s.requests[w.LatestRequestID]
	if latest == nil || !latest.request.finished() || s.activeCorrectionLocked(latest.request) != nil {
		return WorkerIdentity{}, errors.New("worker still has unfinished work")
	}

	adopted, err := s.adoptOwnerLocked(owner, "")
	if err != nil {
		return WorkerIdentity{}, err
	}

	w.WorkerOwner = adopted
	if err := s.persist(w, latest.request); err != nil {
		return WorkerIdentity{}, err
	}
	run.worker = w
	s.notifyDeliveryLocked()
	return w.displayIdentity(), nil
}
