package core

import (
	"cmp"
	"time"
)

// historyRecord is the combined format written through ticket 53.
// Only the migration and read-only views of unmigrated history need
// to choose between multiple saves of the same worker.
type historyRecord struct {
	// WorkerRevision orders saves of the worker across all its request files.
	WorkerRevision uint64 `json:"worker_revision,omitempty"`
	// WorkerRequests is the highest request sequence the worker had at this
	// save. A build without these fields can add requests after a downgrade,
	// and then this save is out of date.
	WorkerRequests int `json:"worker_requests,omitempty"`

	FinishedSince time.Time            `json:"finished_since,omitzero"`
	Worker        Worker               `json:"worker"`
	Request       Request              `json:"request"`
	Submission    *submission          `json:"submission,omitempty"`
	Delivered     *bool                `json:"delivered,omitempty"`
	CostOwner     *recordedWorkerOwner `json:"cost_owner,omitempty"`

	Thinking     []ThinkingBlock  `json:"thinking,omitempty"`
	UnsettledNow []SentNowMessage `json:"unsettled_sent_now,omitempty"`

	recordedWorkerOwner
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
	w.legacyCostOwner = clonePtr(&w.WorkerOwner)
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
