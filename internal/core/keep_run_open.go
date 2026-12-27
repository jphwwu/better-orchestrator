package core

// keptOpen reports whether other's start asked to keep the run of the writer w
// open. A run is one conversation's workers with one run label.
func (w Worker) keptOpen(other Worker) bool {
	return w.Role == writing && w.RunLabel != "" && other.KeepsRunOpen == w.RunLabel && other.OwnerID == w.OwnerID
}

// runKeptOpenLocked reports that auto-close leaves the writer open. The setting
// stays on the record of the worker that was started with it, open or closed,
// so it survives a service restart and covers the run's other writers.
func (s *Service) runKeptOpenLocked(w Worker) bool {
	for _, run := range s.workers {
		if w.keptOpen(run.worker) {
			return true
		}
	}
	// A start that was accepted and then failed made the request as well.
	for _, failed := range s.failedStarts {
		if w.keptOpen(failed) {
			return true
		}
	}
	return false
}
