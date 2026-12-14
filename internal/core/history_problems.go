package core

import (
	"fmt"
	"log"
	"slices"
	"strings"
)

// HistoryProblem is a part of the recorded history that the service did not
// restore: a worker whose records disagree, which it loaded closed, or a
// record file it could not read. Its files stay as they are, so a later,
// fixed build reads them normally.
type HistoryProblem struct {
	// WorkerID is empty for a record file that names no readable worker.
	WorkerID string   `json:"worker_id,omitempty"`
	Files    []string `json:"files"`
	Reason   string   `json:"reason"`
}

func (p HistoryProblem) String() string {
	subject := "record " + strings.Join(p.Files, ", ") + " skipped"
	if p.WorkerID != "" {
		subject = fmt.Sprintf("worker %s loaded closed (records %s)", p.WorkerID, strings.Join(p.Files, ", "))
	}
	return subject + ": " + p.Reason
}

// HistoryProblems returns what the service could not restore at its start.
func (s *Service) HistoryProblems() []HistoryProblem {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneHistoryProblems(s.historyProblems)
}

func cloneHistoryProblems(problems []HistoryProblem) []HistoryProblem {
	if len(problems) == 0 {
		return nil
	}
	cloned := make([]HistoryProblem, len(problems))
	for i, problem := range problems {
		problem.Files = slices.Clone(problem.Files)
		cloned[i] = problem
	}
	return cloned
}

func (s *Service) reportHistoryProblem(problem HistoryProblem) {
	s.historyProblems = append(s.historyProblems, problem)
	if !s.historyCheck {
		log.Printf("Restore history: %s", problem)
	}
}

// setWorkerAside loads a worker whose records disagree as closed. Nothing
// records it again (writeRecord refuses), no cleanup acts on its worktree, branch
// or stored sessions, and no wait delivers its requests. skipped names
// records of the worker that could not be read.
func (s *Service) setWorkerAside(run *workerRun, reason error, skipped ...string) {
	w := &run.worker
	s.markSetAside(w.ID)
	s.closeRecoveredWorker(w)
	w.Status, w.LatestActivity = "closed", "Not restored: "+reason.Error()
	for _, id := range w.RequestIDs {
		if request := s.requests[id]; request != nil {
			// Only in memory: a wait sees an ended request, not a running one.
			end, _, _ := run.recoverOutcome(request)
			request.request = end.request
			request.request.delivered = true
		}
	}
	s.reportWorkerProblem(*w, reason, skipped)
}

// setFailedStartAside reports a start whose records disagree. It stays
// a failed start with its checkout and record as they are.
func (s *Service) setFailedStartAside(w Worker, reason error, skipped ...string) {
	s.markSetAside(w.ID)
	if request := s.requests[w.LatestRequestID]; request != nil {
		request.request.delivered = true
	}
	s.reportWorkerProblem(w, reason, skipped)
}

func (s *Service) reportWorkerProblem(w Worker, reason error, skipped []string) {
	files := slices.Clone(skipped)
	if !s.legacyWorkers[w.ID] {
		files = append(files, workerFilename(w.ID))
	}
	for _, id := range w.RequestIDs {
		files = append(files, id+".json")
	}
	slices.Sort(files)
	s.reportHistoryProblem(HistoryProblem{WorkerID: w.ID, Files: slices.Compact(files), Reason: reason.Error()})
}

func (s *Service) setWorkerIDAside(workerID string, reason error) {
	if run, err := s.workerLocked(workerID); err == nil {
		s.setWorkerAside(run, reason)
	} else if w, found := s.failedStarts[workerID]; found {
		s.setFailedStartAside(w, reason)
	}
}

func (s *Service) markSetAside(workerID string) {
	if s.setAside == nil {
		s.setAside = make(map[string]bool)
	}
	s.setAside[workerID] = true
}
