package core

import "time"

// ProgressCheck asks the coordinator to inspect a tool that has stopped
// reporting progress. The episode number is scoped to the request.
type ProgressCheck struct {
	Episode      int       `json:"episode"`
	LastProgress time.Time `json:"last_progress"`
	Since        time.Time `json:"since"`
	// Resolved marks a replay of an issued bundle after the episode ended.
	Resolved bool `json:"resolved,omitempty"`
}

// RequestProgressCheck identifies another request in a targeted wait.
type RequestProgressCheck struct {
	RequestID string `json:"request_id"`
	WorkerID  string `json:"worker_id"`
	ProgressCheck
}

type toolProgress struct {
	last      time.Time
	episode   int
	confirmed map[string]int
}

func (s *Service) advanceToolProgressLocked(request *requestRun) {
	request.toolProgress.last = s.currentTime()
	request.toolProgress.episode++
	// A wait that confirmed the previous episode may have no progress timer.
	s.notifyDeliveryLocked()
}

func (p *toolProgress) confirm(owner string, episode int) {
	if p.confirmed == nil {
		p.confirmed = make(map[string]int)
	}
	p.confirmed[owner] = max(p.confirmed[owner], episode)
}

func (s *Service) progressCheckLocked(run *workerRun, request *requestRun) (*ProgressCheck, time.Duration) {
	progress := request.toolProgress
	limit := s.stallLimitLocked(run)
	if progress.last.IsZero() || limit <= 0 || run.active != request || !request.watching ||
		request.isCanceled() || run.worker.Closed || run.worker.Status != working ||
		request.heavyWaiting > 0 || !request.request.hasForegroundTool() {
		return nil, 0
	}
	since := progress.last.Add(limit)
	if remaining := since.Sub(s.currentTime()); remaining > 0 {
		return nil, remaining
	}
	return &ProgressCheck{Episode: progress.episode, LastProgress: progress.last, Since: since}, 0
}

func (s *Service) waitProgressCheckLocked(run *workerRun, request *requestRun, owner string) (*ProgressCheck, time.Duration) {
	if request.toolProgress.confirmed[owner] >= request.toolProgress.episode {
		return nil, 0
	}
	return s.progressCheckLocked(run, request)
}

func (s *Service) alsoProgressChecksLocked(main *requestRun, requests []*requestRun, scope runScope) []RequestProgressCheck {
	var checks []RequestProgressCheck
	seen := map[*requestRun]bool{main: true}
	for _, request := range requests {
		if seen[request] {
			continue
		}
		seen[request] = true
		run, visible := s.waitedWorkerLocked(request, scope.owner, scope.private)
		if !visible || !scope.owns(run.worker) {
			continue
		}
		if check, _ := s.waitProgressCheckLocked(run, request, scope.owner); check != nil {
			checks = append(checks, RequestProgressCheck{
				RequestID: request.request.RequestID, WorkerID: request.request.WorkerID, ProgressCheck: *check,
			})
		}
	}
	return checks
}

func (s *Service) progressCheckStatusLocked(run *workerRun, request *requestRun, check *ProgressCheck) RequestStatus {
	status := RequestStatus{Request: s.resultLocked(request.request), RequestWorkerStatus: s.requestWorkerStatusLocked(run, request)}
	status.ProgressCheck = check
	return status
}

// A replay retains its acknowledgment ID and original episode. Flag a
// historical check so a receiver arriving after recovery sees the all-clear.
func (s *Service) markResolvedProgressChecksLocked(statuses []RequestStatus) {
	for i := range statuses {
		status := &statuses[i]
		if status.ProgressCheck == nil {
			continue
		}
		var current *ProgressCheck
		if request := s.requests[status.RequestID]; request != nil {
			if run, err := s.workerLocked(status.WorkerID); err == nil {
				current, _ = s.progressCheckLocked(run, request)
			}
		}
		if current == nil || current.Episode != status.ProgressCheck.Episode {
			resolved := *status.ProgressCheck
			resolved.Resolved = true
			status.ProgressCheck = &resolved
		}
	}
}

func (r Request) hasForegroundTool() bool {
	for _, group := range r.ToolGroups {
		if group.foregroundRunning() {
			return true
		}
	}
	return false
}

func (g ToolGroup) foregroundRunning() bool {
	return g.Status == toolRunning && !g.Background
}
