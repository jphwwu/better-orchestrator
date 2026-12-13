package core

import "errors"

// ClaimWorker links an idle, unowned worker to the calling conversation
// without sending a new task or marking any reply as delivered.
func (s *Service) ClaimWorker(id string, owner WorkerOwner) (WorkerIdentity, error) {
	caller := workerCaller{ownerID: owner.OwnerID}
	// Check whether the caller can claim an unowned worker before looking it up.
	if reason := caller.refusal("", claimWorkerAction); reason != "" {
		return WorkerIdentity{}, errors.New(reason)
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
	if reason := caller.refusal(w.OwnerID, claimWorkerAction); reason != "" {
		return WorkerIdentity{}, errors.New(reason)
	}
	if w.OwnerID != "" {
		return w.displayIdentity(), nil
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
