package tui

// workerHasCancelableWork reports whether the worker has a current or queued
// request that cancellation would stop.
func (m model) workerHasCancelableWork(workerID string) bool {
	for _, worker := range m.data.Workers {
		if worker.ID != workerID {
			continue
		}
		if worker.InCorrectionLoop || worker.Status == "working" || worker.Status == "awaiting approval" {
			return true
		}
		for _, requestID := range worker.RequestIDs {
			request := m.data.Requests[requestID]
			if request.Correction != nil && request.Correction.StopReason == "" {
				return true
			}
			if status := request.Status; status == "queued" || status == "working" {
				return true
			}
		}
	}

	return false
}
