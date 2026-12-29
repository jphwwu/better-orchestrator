package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type requestRecord struct {
	FinishedSince time.Time            `json:"finished_since,omitzero"`
	Request       Request              `json:"request"`
	Submission    *submission          `json:"submission,omitempty"`
	Delivered     *bool                `json:"delivered,omitempty"`
	Thinking      []ThinkingBlock      `json:"thinking,omitempty"`
	CostOwner     *recordedWorkerOwner `json:"cost_owner,omitempty"`
	UnsettledNow  []SentNowMessage     `json:"unsettled_sent_now,omitempty"`
}

type workerRecord struct {
	Worker Worker `json:"worker"`
	recordedWorkerOwner
	LegacyCostOwner       *recordedWorkerOwner             `json:"legacy_cost_owner,omitempty"`
	CopilotSessionCredits map[string]worker.SessionCredits `json:"copilot_session_credits,omitempty"`
	StartsFreshSession    bool                             `json:"starts_fresh_session,omitempty"`
	WorktreeReturned      bool                             `json:"worktree_returned,omitempty"`
	KeepsRunOpenOwner     string                           `json:"keeps_run_open_owner,omitempty"`
}

// Keep the top-level field names used in request history.
type recordedWorkerOwner struct {
	OwnerID     string `json:"worker_owner,omitempty"`
	OwnerSource string `json:"worker_owner_source,omitempty"`
	OwnerLabel  string `json:"worker_owner_label,omitempty"`
	// Records from before explicit labels leave it false: their labels are directory names.
	OwnerLabelSet bool  `json:"worker_owner_label_set,omitempty"`
	OwnerLabelRev int64 `json:"worker_owner_label_rev,omitempty"`
}

func workerFilename(id string) string { return "worker." + id + ".json" }

// An older service ignores new JSON fields. Give a restricted worker a
// versioned runtime on disk so even a service predating Copilot imports
// cannot open it with an unrestricted backend. Only history decodes it.
const projectRuntimeRecord Runtime = "copilot-project-only-v1"

// Older builds reject the role and set the budgeted worker aside.
const budgetRolePrefix = "run-budget-v1:"

func recordWorker(w Worker) workerRecord {
	if w.ProjectOnly {
		w.Runtime = projectRuntimeRecord
	}
	if w.RequiredCases != nil {
		w.Role = w.requiredRole()
	}
	if w.RunBudget != nil {
		w.Role = budgetRolePrefix + w.Role
	}
	owner := w.WorkerOwner
	w.WorkerOwner = WorkerOwner{}
	w.Usage = nil
	w.NativeSessionRevision = 0
	return workerRecord{Worker: w, recordedWorkerOwner: recordedWorkerOwner(owner), CopilotSessionCredits: w.copilotSessionCredits,
		StartsFreshSession: w.startsFreshSession, LegacyCostOwner: (*recordedWorkerOwner)(w.legacyCostOwner), WorktreeReturned: w.worktreeReturned,
		KeepsRunOpenOwner: w.keepsRunOpenOwner}
}

func recordRequest(r Request) requestRecord {
	return requestRecord{Request: r, Submission: r.submission, Delivered: &r.delivered, FinishedSince: r.finishedSince,
		Thinking: r.thinking, CostOwner: (*recordedWorkerOwner)(r.costOwner), UnsettledNow: r.unsettledNow}
}

func (s *requestState) canSave(id string) error {
	// A checkpoint would discard the worker embedded in a combined
	// record. Only migration may replace it, even before recovery has
	// marked the worker as set aside. The read-only probe simulates saves.
	if s.setAside[id] || (!s.historyCheck && s.legacyWorkers[id]) {
		return fmt.Errorf("worker %s was not restored; its records stay unchanged", id)
	}
	if s.pendingWrites {
		return s.finishHistoryWrite()
	}
	return nil
}

func (s *requestState) writeRecord(w Worker, r Request) error {
	if w.ID == "" || w.ID != r.WorkerID {
		return errors.New("request and worker identities do not match")
	}
	if err := s.canSave(w.ID); err != nil {
		return err
	}
	if s.historyCheck {
		return nil
	}
	return s.commitHistory(map[string]any{workerFilename(w.ID): recordWorker(w), r.RequestID + ".json": recordRequest(r)}, nil)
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

func isRequestFile(name string) bool {
	return strings.HasPrefix(name, "request_") && strings.HasSuffix(name, ".json")
}

func isWorkerFile(name string) bool {
	return strings.HasPrefix(name, "worker.") && strings.HasSuffix(name, ".json")
}

// Load workers before attaching requests, but keep the order of the first
// request file for each conversation. A worker lists its requests so even
// a missing file or an empty one can be attributed to the right worker.
func (s *requestState) readHistoryRecords() ([]unreadableRecord, error) {
	files, err := historyFiles(s.stateDir)
	if err != nil {
		return nil, err
	}
	workers, byRequest, unreadable := readWorkerFiles(files)
	s.legacyWorkers = make(map[string]bool)
	runs := map[string]*workerRun{}
	legacy := map[string]*workerHistory{}
	for _, file := range files {
		name := file.name
		if !isRequestFile(name) {
			continue
		}
		var record historyRecord
		data, err := file.read(&record)
		id := strings.TrimSuffix(name, ".json")
		expected := byRequest[id]
		delete(byRequest, id)

		var w Worker
		if err == nil {
			w, err = record.owner(workers, expected)
		}
		if err == nil {
			err = s.restoreRequest(runs, legacy, record, w, name)
		}
		if err == nil && record.Worker.ID != "" {
			s.legacyWorkers[w.ID] = true
		}
		if err != nil {
			ids := recordWorkerIDs(data)
			if expected != "" && !slices.Contains(ids, expected) {
				ids = append(ids, expected)
			}
			unreadable = append(unreadable, unreadableRecord{name, err, ids})
		}
	}
	for id, owner := range byRequest {
		unreadable = append(unreadable, unreadableRecord{id + ".json", errors.New("missing request record"), []string{owner}})
	}
	for _, h := range legacy {
		h.restore()
	}
	// A broken latest request will set the worker aside. Keep a readable
	// latest request for its in-memory, closed view.
	for _, run := range runs {
		if !slices.Contains(run.worker.RequestIDs, run.worker.LatestRequestID) {
			run.worker.LatestRequestID = run.worker.RequestIDs[0]
		}
	}
	// Both the running service and the read-only archive expose old reviews as panels.
	for _, run := range s.requests {
		r := &run.request
		s.restoreLegacyReviewer(r.Review, r.Reviewer, runs)
		for i := range r.ReviewHistory {
			s.restoreLegacyReviewer(&r.ReviewHistory[i], r.Reviewer, runs)
		}
	}
	return unreadable, nil
}

func readWorkerFiles(files []historyFile) (map[string]Worker, map[string]string, []unreadableRecord) {
	var unreadable []unreadableRecord
	workers := map[string]Worker{}
	byRequest := map[string]string{}
	for _, file := range files {
		name := file.name
		if !isWorkerFile(name) {
			continue
		}
		id := strings.TrimSuffix(strings.TrimPrefix(name, "worker."), ".json")
		var record workerRecord
		_, err := file.read(&record)
		if err == nil && (id == "" || record.Worker.ID != id) {
			err = errors.New("worker identity does not match filename")
		}
		if err != nil {
			unreadable = append(unreadable, unreadableRecord{name, err, []string{id}})
			continue
		}
		w := record.Worker
		role, guarded := strings.CutPrefix(w.Role, budgetRolePrefix)
		if guarded != (w.RunBudget != nil) || guarded && (!w.RunBudget.valid() || record.OwnerID == "") {
			unreadable = append(unreadable, unreadableRecord{name, errors.New("invalid run budget membership"), []string{id}})
			continue
		}
		w.Role = role
		if w.RequiredCases != nil || strings.HasPrefix(w.Role, requiredRolePrefix) {
			if w.RequiredCases == nil || w.Role != w.requiredRole() || w.ProjectOnly || w.Runtime == projectRuntimeRecord || validateRequiredCases(w.RequiredCases, len(w.CheckCommands)) != nil {
				unreadable = append(unreadable, unreadableRecord{name, errors.New("invalid or missing required cases"), []string{id}})
				continue
			}
			w.Role = writing
		}
		if w.Runtime == projectRuntimeRecord {
			// A prior service may have re-saved the record without project_only.
			w.ProjectOnly = true
			w.Runtime = RuntimeCopilot
		}
		if w.ProjectOnly && w.Runtime != RuntimeCopilot {
			unreadable = append(unreadable, unreadableRecord{name, errors.New("project_only requires Copilot CLI"), []string{id}})
			continue
		}
		w.WorkerOwner = WorkerOwner(record.recordedWorkerOwner).normalized()
		if record.LegacyCostOwner != nil {
			owner := WorkerOwner(*record.LegacyCostOwner).normalized()
			w.legacyCostOwner = &owner
		} else if w.RunBudget == nil {
			w.legacyCostOwner = clonePtr(&w.WorkerOwner)
		}
		w.copilotSessionCredits = record.CopilotSessionCredits
		w.startsFreshSession = record.StartsFreshSession
		w.worktreeReturned = record.WorktreeReturned
		w.keepsRunOpenOwner = record.KeepsRunOpenOwner
		if len(w.RequestIDs) == 0 || !slices.Contains(w.RequestIDs, w.LatestRequestID) || ((w.StartupFailed || w.StartupPending) && len(w.RequestIDs) != 1) {
			unreadable = append(unreadable, unreadableRecord{name, errors.New("invalid request list"), []string{id}})
			continue
		}
		for _, rid := range w.RequestIDs {
			if other := byRequest[rid]; other != "" {
				unreadable = append(unreadable, unreadableRecord{name, errors.New("duplicate request ID"), []string{id, other}})
			}
			byRequest[rid] = id
		}
		w.RequestIDs = nil
		workers[id] = w
	}

	return workers, byRequest, unreadable
}

// A combined record is a migration input. A separate request must
// have exactly one matching entry in its worker's request list.
func (record historyRecord) owner(workers map[string]Worker, expected string) (Worker, error) {
	w, separate := workers[record.Request.WorkerID]
	if record.Worker.ID != "" {
		if separate || expected != "" {
			return Worker{}, errors.New("both combined and separate worker records")
		}
		w = record.Worker
		w.WorkerOwner = WorkerOwner(record.recordedWorkerOwner).normalized()
		return w, nil
	}
	if !separate {
		return Worker{}, errors.New("missing worker record")
	}
	if expected != w.ID {
		return Worker{}, errors.New("worker and request list disagree")
	}
	return w, nil
}

func (s *requestState) restoreRequest(runs map[string]*workerRun, legacy map[string]*workerHistory, record historyRecord, worker Worker, name string) error {
	r := record.Request
	if record.CostOwner != nil {
		owner := WorkerOwner(*record.CostOwner).normalized()
		r.costOwner = &owner
	}
	r.thinking = record.Thinking
	r.unsettledNow = record.UnsettledNow
	filterRestoredOutput(&r)
	worker.RunLabel = workerLabel(worker.RunLabel)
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
		s.skippedStarts = append(s.skippedStarts, worker)
		return nil
	}

	if worker.StartupPending || worker.StartupFailed {
		worker.LatestRequestID = r.RequestID
		worker.RequestIDs = []string{r.RequestID}
		s.failedStarts[worker.ID] = worker
	} else {
		run := runs[worker.ID]
		if run == nil {
			run = &workerRun{wake: make(chan struct{}, 1), resumeStoredSession: true}
			runs[worker.ID] = run
			s.workers = append(s.workers, run)
			if record.Worker.ID != "" {
				legacy[worker.ID] = &workerHistory{run: run, saves: make(map[string]workerSave)}
			} else {
				run.worker = worker
			}
		}
		if h := legacy[worker.ID]; h != nil {
			h.add(r.RequestID, workerSave{worker: worker, sequence: r.Sequence, queued: r.Status == queued, revision: record.WorkerRevision, requests: record.WorkerRequests})
		} else {
			run.worker.RequestIDs = append(run.worker.RequestIDs, r.RequestID)
		}
	}
	request := &requestRun{request: r, done: make(chan struct{})}
	close(request.done)
	s.indexRequestLocked(request)

	return nil
}
