package core

// keptOpen reports whether the start of declaring asked to keep the run of the
// writer w open. A run is one conversation's workers with one run label. The
// conversation is the one that declared it, not the one that owns declaring
// now. A private session holds only one conversation.
func (w Worker) keptOpen(declaring Worker, private bool) bool {
	if w.Role != writing || w.RunLabel == "" || declaring.KeepsRunOpen != w.RunLabel {
		return false
	}
	// Writers without an owner are unrelated to each other in the shared
	// service, so no declaration there covers them.
	return private || w.OwnerID != "" && declaring.keepsRunOpenOwner == w.OwnerID
}

// runKeptOpenLocked reports that auto-close leaves the writer open. The setting
// stays on the record of the worker that was started with it, open or closed,
// so it survives a service restart and covers the run's other writers.
func (s *Service) runKeptOpenLocked(w Worker) bool {
	for _, run := range s.workers {
		if w.keptOpen(run.worker, s.privateSession) {
			return true
		}
	}
	// A start that was accepted and then failed made the request as well.
	for _, failed := range s.failedStarts {
		if w.keptOpen(failed, s.privateSession) {
			return true
		}
	}
	return false
}
