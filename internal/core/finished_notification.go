package core

// WorkerFinished describes a request that ended while no TUI showed its
// worker. It carries no request content.
type WorkerFinished struct {
	WorkerID  string
	RequestID string
	Status    string
}

// SetWorkerFinishedNotifier registers the function that learns about a request
// that ended while no TUI showed its worker.
func (s *Service) SetWorkerFinishedNotifier(notify func(WorkerFinished)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.notifyFinished = notify
}

// announceFinishedLocked reports a request that ended in this running service,
// once. A request whose conversation a TUI shows stays silent. Recovery marks
// the requests a restart cut short as interrupted without announcing them, and
// a start that never produced a worker does not announce either, and neither
// does a request that a new message interrupted: its worker goes on.
func (s *Service) announceFinishedLocked(worker Worker, request Request) {
	if worker.ReviewOf != "" || s.notifyFinished == nil || s.conversationViews[worker.ID] > 0 || request.InterruptedBy != "" {
		return
	}

	go s.notifyFinished(WorkerFinished{WorkerID: worker.ID, RequestID: request.RequestID, Status: request.Status})
}
