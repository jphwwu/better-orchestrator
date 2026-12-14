package core

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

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

func (s *requestState) writeRecord(worker Worker, request Request) error {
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

// readHistoryRecords reads the request records of the state directory. It
// fails only when the directory cannot be read.
func (s *requestState) readHistoryRecords() ([]unreadableRecord, error) {
	entries, err := os.ReadDir(s.stateDir)
	if err != nil {
		return nil, err
	}

	histories := make(map[string]*workerHistory)
	var unreadable []unreadableRecord
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "request_") || !strings.HasSuffix(name, ".json") {
			continue
		}

		if workerIDs, err := s.readHistoryRecord(histories, entry); err != nil {
			unreadable = append(unreadable, unreadableRecord{name: name, err: err, workerIDs: workerIDs})
		}
	}

	// Validate the stored latest request only once all its worker's files are in.
	workers := make(map[string]*workerRun, len(histories))
	for id, history := range histories {
		history.restore()
		workers[id] = history.run
	}

	// Both the running service and the read-only archive expose old reviews as panels.
	for _, run := range s.requests {
		r := &run.request
		s.restoreLegacyReviewer(r.Review, r.Reviewer, workers)
		for i := range r.ReviewHistory {
			s.restoreLegacyReviewer(&r.ReviewHistory[i], r.Reviewer, workers)
		}
	}
	return unreadable, nil
}

// readHistoryRecord restores one request record. When it fails, it returns
// the workers the record names, as far as it can be read.
func (s *requestState) readHistoryRecord(histories map[string]*workerHistory, entry os.DirEntry) ([]string, error) {
	if !entry.Type().IsRegular() {
		return nil, errors.New("not a regular history file")
	}

	name := entry.Name()
	data, err := os.ReadFile(filepath.Join(s.stateDir, name))
	if err != nil {
		return nil, err
	}

	var record historyRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return recordWorkerIDs(data), err
	}

	if err := s.restoreRequest(histories, record, name); err != nil {
		return recordWorkerIDs(data), err
	}
	return nil, nil
}

func (s *requestState) restoreRequest(histories map[string]*workerHistory, record historyRecord, name string) error {
	r, worker := record.Request, record.Worker
	r.thinking = record.Thinking
	worker.RunLabel = workerLabel(worker.RunLabel)
	worker.WorkerOwner = WorkerOwner(record.recordedWorkerOwner).normalized()
	// Records from before delivery existed stay delivered even if recovery interrupts them.
	r.finishedSince = record.FinishedSince
	r.delivered = record.Delivered == nil || *record.Delivered

	worker.Runtime = worker.Runtime.orDefault()
	// Requests recorded before the runtime field carry the runtime of their worker.
	if r.Runtime == "" {
		r.Runtime = worker.Runtime
	}
	if r.RequestID+".json" != name || worker.ID == "" || worker.ID != r.WorkerID || filepath.Base(worker.ID) != worker.ID {
		return errors.New("request and worker identities do not match")
	}

	// Records from the single-request implementation predate sender and sequence fields.
	if r.Sequence == 0 && r.Sender == "" {
		r.Sequence, r.Sender = 1, Coordinator
	}

	if r.Sequence < 1 || (r.Sender != Coordinator && r.Sender != User) {
		return errors.New("invalid request sequence or sender")
	}

	if record.Submission != nil {
		if record.Submission.ID == "" || s.submissions[record.Submission.ID] != nil {
			return errors.New("invalid or duplicate submission ID")
		}

		if record.Submission.Role != "" && record.Submission.Profile == "" {
			record.Submission.Runtime = record.Submission.Runtime.orDefault()
		}
		r.submission = record.Submission
	}

	// Archive reads include only provisioned conversations and never recover a start.
	if s.failedStarts == nil && (worker.StartupPending || worker.StartupFailed) {
		return nil
	}

	s.workerRevision = max(s.workerRevision, record.WorkerRevision)
	if worker.StartupPending || worker.StartupFailed {
		worker.LatestRequestID = r.RequestID
		s.failedStarts[worker.ID] = worker
		request := &requestRun{request: r, done: make(chan struct{})}
		close(request.done)
		s.indexRequestLocked(request)
		return nil
	}

	history := histories[worker.ID]
	if history == nil {
		history = &workerHistory{run: &workerRun{wake: make(chan struct{}, 1), resumeStoredSession: true}, saves: make(map[string]workerSave)}
		histories[worker.ID] = history
		s.workers = append(s.workers, history.run)
	}
	history.add(r.RequestID, workerSave{
		worker: worker, sequence: r.Sequence, queued: record.Request.Status == queued,
		revision: record.WorkerRevision, requests: record.WorkerRequests,
	})

	request := &requestRun{request: r, done: make(chan struct{})}
	close(request.done)
	s.indexRequestLocked(request)

	return nil
}

// workerSave is the worker as one of its request records holds it.
type workerSave struct {
	worker   Worker
	sequence int
	queued   bool
	revision uint64
	requests int
}

// workerHistory collects the saves of one worker by request ID until all its
// records are read. An interrupt can have the highest sequence and still run
// before the worker's latest request.
type workerHistory struct {
	run             *workerRun
	saves           map[string]workerSave
	newest, highest string
}

func (h *workerHistory) add(id string, save workerSave) {
	h.run.worker.RequestIDs = append(h.run.worker.RequestIDs, id)
	h.run.worker.keepClosureAndSessions(save.worker)
	h.saves[id] = save
	if h.newest == "" || save.revision > h.saves[h.newest].revision {
		h.newest = id
	}
	if h.highest == "" || save.sequence > h.saves[h.highest].sequence {
		h.highest = id
	}
}

func (h *workerHistory) restore() {
	save, highest := h.saves[h.newest], h.saves[h.highest]
	if save.revision == 0 || save.requests < highest.sequence {
		// A build without revisions wrote the newest requests. The highest
		// sequence names the request that ends the queue, whose record
		// carries later changes such as a model, a name or a claim. Only
		// while that one is queued can an interrupt ahead of it have given
		// the worker to another conversation; a claim waits for its end.
		save = highest
		if last, ok := h.saves[highest.worker.LatestRequestID]; ok {
			save = last
			if owner := highest.worker.OwnerID; last.queued && owner != "" && owner != last.worker.OwnerID {
				save.worker.WorkerOwner = highest.worker.WorkerOwner
			}
		}
	}

	latest := save.worker.LatestRequestID
	if _, ok := h.saves[latest]; !ok {
		latest = h.highest
	}
	w := save.worker
	w.LatestRequestID, w.RequestIDs = latest, h.run.worker.RequestIDs
	w.keepClosureAndSessions(h.run.worker)
	h.run.worker, h.saves = w, nil
}

func (w *Worker) keepClosureAndSessions(other Worker) {
	// Closure is permanent, even if an archive read spans several request replacements.
	w.Closed = w.Closed || other.Closed
	w.CloseReason = cmp.Or(w.CloseReason, other.CloseReason)
	w.ClosedBy = cmp.Or(w.ClosedBy, other.ClosedBy)
	w.ClosedAt = cmp.Or(w.ClosedAt, other.ClosedAt)
	if other.NativeSessionRevision > w.NativeSessionRevision {
		w.NativeSessionRevision = other.NativeSessionRevision
		w.NativeSessionID = other.NativeSessionID
		w.AbandonedSessionIDs = other.AbandonedSessionIDs
	}
}
