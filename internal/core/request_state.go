package core

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// requestState owns the service's workers and requests. Service.mu protects
// both the records and the runtime handles that refer to them. The archive
// leaves failedStarts nil to skip workers that never finished startup.
type requestState struct {
	stateDir       string
	workers        []*workerRun
	failedStarts   map[string]Worker
	requests       map[string]*requestRun
	submissions    map[string]*requestRun
	workerRevision uint64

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

// A failed save publishes none of the proposed changes, including the
// revision. Callers prepare values off to the side and clone any slices
// they change. Only this module chooses which request carries a worker.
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
	return s.persist(next, latest.request)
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

// checkpoint records facts already observed, such as a streamed reply or
// a cancel sent to the runtime. As with every save, failure leaves memory
// exactly as it was on entry. A subsequent checkpoint includes these facts.
// Always resolve the current worker, even for an older request.
func (s *requestState) checkpoint(request *Request) error {
	w := s.requestWorkerLocked(*request)
	if w.ID == "" {
		return ErrWorkerNotFound
	}
	return s.persist(w, *request)
}

// admitWorker records the receipt before the service starts provisioning.
func (s *requestState) admitWorker(run *workerRun, first *requestRun) error {
	w := run.worker
	w.LatestRequestID = first.request.RequestID
	w.RequestIDs = []string{w.LatestRequestID}
	if err := s.persist(w, first.request); err != nil {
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
		if err := s.persist(w, request.request); err != nil {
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
	if err := s.persist(w, r); err != nil {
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
	// A queued cancellation has a known end even though it never started.
	// Keep StartedAt zero so no execution time is attributed to it.
	at := time.Now()
	r.Status, r.FinishedAt = status, at
	r.thinking = slices.Clone(r.thinking)
	r.finishThinking(at)
	if status == canceled {
		if r.CanceledBy == nil {
			if source == nil {
				source = request.serviceCancelSource()
			}
			cancel := *source
			cancel.At = at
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
		if w.ReviewOf != "" && !w.Closed {
			w.Closed, w.ClosedAt = true, at
		}
	case run.active == nil:
		w.Status, w.LatestActivity = ready, "Queued requests canceled"
	}
	return requestEnd{worker: w, request: r}
}

func (s *requestState) endRequest(run *workerRun, request *requestRun, end requestEnd) error {
	if err := s.persist(end.worker, end.request); err != nil {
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

type historyRecord struct {
	// WorkerRevision orders saves of the worker across all its request files.
	WorkerRevision uint64 `json:"worker_revision,omitempty"`
	// WorkerRequests is the highest request sequence the worker had at this
	// save. A build without these fields can add requests after a downgrade,
	// and then this save is out of date.
	WorkerRequests int `json:"worker_requests,omitempty"`

	FinishedSince time.Time   `json:"finished_since,omitzero"`
	Worker        Worker      `json:"worker"`
	Request       Request     `json:"request"`
	Submission    *submission `json:"submission,omitempty"`
	Delivered     *bool       `json:"delivered,omitempty"`

	Thinking []ThinkingBlock `json:"thinking,omitempty"`

	recordedWorkerOwner
}

// Keep the top-level field names used in request history.
type recordedWorkerOwner struct {
	OwnerID    string `json:"worker_owner,omitempty"`
	OwnerLabel string `json:"worker_owner_label,omitempty"`
	// Records from before explicit labels leave it false: their labels are directory names.
	OwnerLabelSet bool  `json:"worker_owner_label_set,omitempty"`
	OwnerLabelRev int64 `json:"worker_owner_label_rev,omitempty"`
}

func (s *requestState) persist(worker Worker, request Request) error {
	if s.setAside[worker.ID] || s.setAside[request.WorkerID] {
		return fmt.Errorf("worker %s was not restored; its records stay unchanged", request.WorkerID)
	}
	// The sequence identifies the conversation order without duplicating its ID list across records.
	requests := max(len(worker.RequestIDs), request.Sequence)
	worker.RequestIDs = nil
	worker.Usage = nil

	// Keep ownership in the history record's existing fields.
	owner := worker.WorkerOwner
	worker.WorkerOwner = WorkerOwner{}
	// The service lock serializes saves. Even a late delivery of an old
	// request writes the current worker, independently of request sequence.
	record := historyRecord{
		WorkerRevision: s.workerRevision + 1, WorkerRequests: requests,
		Worker: worker, Request: request, Submission: request.submission, Delivered: &request.delivered,
		FinishedSince: request.finishedSince, Thinking: request.thinking, recordedWorkerOwner: recordedWorkerOwner(owner),
	}
	if err := s.writeState(request.RequestID+".json", record); err != nil {
		return err
	}
	s.workerRevision = record.WorkerRevision
	return nil
}

func (s *requestState) writeState(filename string, record any) error {
	if s.historyCheck {
		return nil
	}
	file, err := os.CreateTemp(s.stateDir, ".state-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()

	if err := json.NewEncoder(file).Encode(record); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(s.stateDir, filename))
}
