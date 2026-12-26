package core

import (
	"fmt"
	"slices"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// requestState owns the service's workers and requests. Service.mu protects
// both the records and the runtime handles that refer to them. The archive
// leaves failedStarts nil to skip workers that never finished startup.
type requestState struct {
	stateDir     string
	workers      []*workerRun
	failedStarts map[string]Worker
	// skippedStarts are the starts that failed or never finished, when
	// failedStarts is nil.
	skippedStarts   []Worker
	requests        map[string]*requestRun
	submissions     map[string]*requestRun
	legacyWorkers   map[string]bool
	migrationBackup string
	pendingWrites   bool
	// Tests take a crash snapshot after each filesystem change.
	afterHistoryWrite func()

	// Restoring a broken worker leaves its records untouched.
	setAside map[string]bool
	// CheckHistory runs recovery without changing files or checkouts.
	historyCheck bool
}

func newRequestState(dir string) requestState {
	return requestState{stateDir: dir, failedStarts: make(map[string]Worker), requests: make(map[string]*requestRun), submissions: make(map[string]*requestRun)}
}

func (s *requestState) workerLocked(workerID string) (*workerRun, error) {
	for _, run := range s.workers {
		if run.worker.ID == workerID {
			return run, nil
		}
	}

	return nil, ErrWorkerNotFound
}

// removeWorkerLocked takes a worker out of the addressable worker list.
func (s *requestState) removeWorkerLocked(run *workerRun) {
	if index := slices.Index(s.workers, run); index >= 0 {
		s.workers = slices.Delete(s.workers, index, index+1)
	}
}

func (s *requestState) indexRequestLocked(run *requestRun) {
	request := run.request
	s.requests[request.RequestID] = run
	if request.submission != nil {
		s.submissions[request.submission.ID] = run
	}
	for _, message := range request.SentNow {
		if message.SubmissionID != "" {
			s.submissions[message.SubmissionID] = run
		}
	}
}

// A failed save publishes none of the proposed changes. Callers prepare
// values off to the side and clone any slices they change.
func (s *requestState) saveWorker(run *workerRun, next Worker) error {
	if err := s.saveWorkerRecord(next); err != nil {
		return err
	}
	run.worker = next
	return nil
}

func (s *requestState) saveFailedStart(next Worker) error {
	if err := s.saveWorkerRecord(next); err != nil {
		return err
	}
	s.failedStarts[next.ID] = next
	return nil
}

func (s *requestState) saveWorkerRecord(next Worker) error {
	latest := s.requests[next.LatestRequestID]
	if latest == nil || latest.request.WorkerID != next.ID {
		return fmt.Errorf("worker %s has no latest request", next.ID)
	}
	if err := s.canSave(next.ID); err != nil {
		return err
	}
	return s.writeState(workerFilename(next.ID), recordWorker(next))
}

// The archive clock belongs to the last request. Its save also commits
// the permanent removal mark before the worker loop is woken to exit.
func (s *requestState) saveFinishedState(run *workerRun, since time.Time, removed bool) error {
	w := run.worker
	latest := &s.requests[w.LatestRequestID].request
	next := *latest
	next.finishedSince = since
	if !removed {
		return s.saveRequest(latest, next)
	}
	w.markWorktreeRemoved()
	if err := s.writeRecord(w, next); err != nil {
		return err
	}
	latest.finishedSince = since
	run.worker = w
	run.wakeAfterRemoval()
	return nil
}

// requestWorkerLocked returns the worker of a request, also of a failed
// start.
func (s *requestState) requestWorkerLocked(request Request) Worker {
	if run, err := s.workerLocked(request.WorkerID); err == nil {
		return run.worker
	}
	return s.failedStarts[request.WorkerID]
}

// saveRequest publishes a proposed request change only after the save.
// In particular an unrecorded delivery is still available to the receiver.
func (s *requestState) saveRequest(current *Request, next Request) error {
	if err := s.checkpoint(&next); err != nil {
		return err
	}
	*current = next
	return nil
}

// recordCopilotCredits commits both sides of a checkpoint together. Only
// the changed fields are published, so an observation cannot rewrite the
// worker or request identities while they are in use.
func (s *Service) recordCopilotCredits(run *workerRun, request *requestRun, sessionID string, state worker.SessionCredits, usage worker.RequestUsage) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	nextWorker := run.worker
	owned := nextWorker.ownedSessions()
	sessions := make(map[string]worker.SessionCredits, len(owned))
	for id, previous := range nextWorker.copilotSessionCredits {
		if previous.Exhausted != "" || slices.Contains(owned, id) {
			sessions[id] = previous
		}
	}
	sessions[sessionID] = state
	nextWorker.copilotSessionCredits = sessions
	nextRequest := request.request
	if usage.Credits != nil {
		nextRequest.Cost = nextRequest.Cost.clone()
		if nextRequest.Cost == nil {
			nextRequest.Cost = &CostRecord{}
		}
		nextRequest.Cost.add(RuntimeCopilot, usage)
	}
	if err := s.writeRecord(nextWorker, nextRequest); err != nil {
		s.budgetMeterFailedLocked(request)
		if state.Exhausted != "" && run.worker.copilotSessionCredits[sessionID].Exhausted == "" {
			if run.unsavedCopilotCap == nil {
				run.unsavedCopilotCap = make(map[string]worker.SessionCredits)
			}
			run.unsavedCopilotCap[sessionID] = state
		}
		return fmt.Errorf("record Copilot CLI credits: %w", err)
	}
	delete(run.unsavedCopilotCap, sessionID)
	run.worker.copilotSessionCredits = sessions
	if usage.Credits != nil {
		request.request.Cost = nextRequest.Cost
	}
	return nil
}

// checkpoint records facts already observed, such as a streamed reply or
// a cancel sent to the runtime. As with every save, failure leaves memory
// exactly as it was on entry. A subsequent checkpoint includes these facts.
// A late delivery must never write the worker.
func (s *requestState) checkpoint(request *Request) error {
	w := s.requestWorkerLocked(*request)
	if w.ID == "" {
		return ErrWorkerNotFound
	}
	if err := s.canSave(w.ID); err != nil {
		return err
	}
	return s.writeState(request.RequestID+".json", recordRequest(*request))
}

// The runtime already took the message. Only ownership depends on saving
// the confirmation, on the running request even if another is queued.
func (s *requestState) saveSentNow(run *workerRun, request Request, owner WorkerOwner) error {
	next := run.worker
	next.WorkerOwner = owner
	if err := s.writeRecord(next, request); err != nil {
		return err
	}
	run.worker = next
	return nil
}

// admitWorker records the receipt before the service starts provisioning.
func (s *requestState) admitWorker(run *workerRun, first *requestRun) error {
	w := run.worker
	w.LatestRequestID = first.request.RequestID
	w.RequestIDs = []string{w.LatestRequestID}
	if err := s.writeRecord(w, first.request); err != nil {
		return err
	}
	run.worker, run.active = w, first
	s.workers = append(s.workers, run)
	s.indexRequestLocked(first)
	return nil
}

// acceptRequest starts a follow-up immediately on an idle worker. An
// interrupt queues behind earlier interrupts but ahead of ordinary work.
// The request ending the queue remains latest even when its sequence is
// lower than the interrupt's.
func (s *requestState) acceptRequest(run *workerRun, w Worker, request *requestRun, front bool) (endsQueue bool, err error) {
	position := len(run.queue)
	if front {
		for i, waiting := range run.queue {
			if !waiting.front {
				position = i
				break
			}
		}
	}
	endsQueue = position == len(run.queue)
	if endsQueue {
		w.LatestRequestID = request.request.RequestID
	}
	w.RequestIDs = append(slices.Clip(w.RequestIDs), request.request.RequestID)
	if run.active == nil && len(run.queue) == 0 {
		if err := s.startRequest(run, w, request); err != nil {
			return false, err
		}
	} else {
		if err := s.writeRecord(w, request.request); err != nil {
			return false, err
		}
		run.worker = w
		request.front = front
		run.queue = slices.Insert(run.queue, position, request)
	}
	s.indexRequestLocked(request)
	return endsQueue, nil
}

// startRequest publishes a running request only after its start is durable.
// The first request already owns the provisioning slot. A queued request
// stays at the head until it can start or ends with the save error.
func (s *requestState) startRequest(run *workerRun, w Worker, request *requestRun) error {
	w.StartupPending = false
	w.Status, w.LatestActivity = working, "Starting request"
	r := request.request
	r.Status, r.StartedAt = working, time.Now()
	if err := s.writeRecord(w, r); err != nil {
		return err
	}
	run.worker, request.request = w, r
	run.active = request
	run.dequeue(request)
	return nil
}

func (run *workerRun) dequeue(request *requestRun) {
	if len(run.queue) > 0 && run.queue[0] == request {
		run.queue[0] = nil
		run.queue = run.queue[1:]
	}
}

// requestEnd is the proposed outcome. The service can attach a reply,
// checkout or panel before the one save that makes the request terminal.
type requestEnd struct {
	worker  Worker
	request Request
}

func (run *workerRun) ending(request *requestRun, status string, source *CancelSource) requestEnd {
	w, r := run.worker, request.request
	r.Status = status
	if status == interrupted {
		// The restart time would include downtime in the duration.
		r.FinishedAt = time.Time{}
		if request.request.Status == queued {
			r.Error = "No start or outcome was recorded for this queued request."
		} else if w.Role == writing {
			// Changes made since the crash can affect a later inspection.
			// Keep the saved starting revision separate.
			r.RequestWorktreeOutcome = RequestWorktreeOutcome{WorktreeOutcome: "unknown"}
			r.Error = "No final outcome was recorded. " + worker.UncertainWriteNote
		} else {
			r.Error = "No final outcome was recorded. Inspect partial changes before retrying."
		}
	} else {
		// A queued cancellation has a known end even though it never started.
		r.FinishedAt = time.Now()
		r.thinking = slices.Clone(r.thinking)
		r.finishThinking(r.FinishedAt)
	}
	if status == canceled {
		if r.CanceledBy == nil {
			if source == nil {
				source = request.serviceCancelSource()
			}
			cancel := *source
			cancel.At = r.FinishedAt
			r.CanceledBy = &cancel
		}
		r.ToolGroups = slices.Clone(r.ToolGroups)
		for i := range r.ToolGroups {
			if r.ToolGroups[i].Status == toolRunning {
				r.ToolGroups[i].Status = canceled
			}
		}
	}
	switch {
	case w.StartupPending:
		w.StartupPending, w.StartupFailed = false, true
		w.Status, w.LatestActivity = status, "Runtime startup failed"
		if status == canceled || status == interrupted {
			w.LatestActivity = "Start " + status
		}
	case run.active == request || status != canceled:
		w.Status, w.LatestActivity = ready, finishedRequestActivity(status)
		// A request whose start failed can still be at the head.
		if len(run.queue) > 0 && run.queue[len(run.queue)-1] != request {
			w.Status, w.LatestActivity = working, "Starting next request"
		}
		// Recovery closes interrupted reviewers when restoring the panel.
		if w.ReviewOf != "" && !w.Closed && status != interrupted {
			w.Closed, w.ClosedAt = true, r.FinishedAt
		}
	case run.active == nil:
		w.Status, w.LatestActivity = ready, "Queued requests canceled"
	}
	return requestEnd{worker: w, request: r}
}

func (s *requestState) endRequest(run *workerRun, request *requestRun, end requestEnd) error {
	if err := s.writeRecord(end.worker, end.request); err != nil {
		return err
	}
	s.publishEnd(run, request, end)
	return nil
}

func (s *requestState) publishEnd(run *workerRun, request *requestRun, end requestEnd) {
	run.worker, request.request = end.worker, end.request
	if run.active == request {
		run.active = nil
	}
	run.dequeue(request)
	if end.worker.StartupFailed {
		s.removeWorkerLocked(run)
		s.failedStarts[end.worker.ID] = end.worker
	}
}
