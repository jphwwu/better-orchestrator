package core

import (
	"cmp"
	"slices"
)

const closedWorkerListLimit = 50

// ListClosedWorkers returns the most recently closed workers of a conversation,
// with the same ownership defaults as ListWorkers.
func (s *Service) ListClosedWorkers(ownerID string, all bool, label string) WorkerList {
	s.mu.Lock()
	defer s.mu.Unlock()

	label = workerLabel(label)
	var matches []*workerRun
	for _, run := range s.workers {
		w := run.worker
		if s.isClosedWorkerLocked(run) && (all || ownerID == "" || w.OwnerID == ownerID) &&
			(label == "" || w.RunLabel == label) {
			matches = append(matches, run)
		}
	}
	slices.SortFunc(matches, func(a, b *workerRun) int {
		if order := b.worker.ClosedAt.Compare(a.worker.ClosedAt); order != 0 {
			return order
		}
		return cmp.Compare(a.worker.ID, b.worker.ID)
	})

	count := min(len(matches), closedWorkerListLimit)
	list := WorkerList{Workers: make([]Worker, 0, count), Omitted: len(matches) - count}
	for _, run := range matches[:count] {
		w := run.worker
		entry := Worker{
			ID: w.ID, WorkerIdentity: w.displayIdentity(), Runtime: w.Runtime, Role: w.Role,
			Repository: w.Repository, Status: "closed", Closed: true, ClosedAt: w.ClosedAt,
			KeepsRunOpen:    w.KeepsRunOpen,
			LatestRequestID: w.LatestRequestID, RequestIDs: slices.Clone(w.RequestIDs),
			RunBudget: clonePtr(w.RunBudget), RunCostGroup: s.runCostWorkerLocked(w).costGroup(),
		}
		if w.OwnerID != "" {
			entry.OwnerLabel = w.WorkerOwner.normalized().OwnerLabel
		}
		if latest := s.requests[w.LatestRequestID]; latest != nil {
			entry.LatestRequestStatus = latest.request.Status
			entry.LatestRequestCost = costView(latest.request.Cost)
			if latest.request.Check != nil {
				entry.LatestCheckStatus = latest.request.Check.Status
			}
		}
		list.Workers = append(list.Workers, entry)
	}
	list.RunCostReports = s.runCostReportsLocked(list.Workers, ownerID, all)
	return list
}

func (s *Service) isClosedWorkerLocked(run *workerRun) bool {
	return run.worker.Closed && run.hasStopped() && !s.setAside[run.worker.ID]
}

// closedWorkersForRunLocked returns only the fields ps needs to count closed
// workers within its conversation and repository filters.
func (s *Service) closedWorkersForRunLocked(label string) []Worker {
	var workers []Worker
	for _, run := range s.workers {
		w := run.worker
		if w.RunLabel != label || !s.isClosedWorkerLocked(run) {
			continue
		}
		repository := w
		if request := s.requests[w.ReviewOf]; request != nil {
			if writer, err := s.workerLocked(request.request.WorkerID); err == nil {
				repository = writer.worker
			}
		}
		entry := Worker{
			ID: w.ID, Repository: repository.Repository, WorkerIdentity: WorkerIdentity{RunLabel: w.RunLabel},
			WorkerOwner: WorkerOwner{OwnerID: w.OwnerID}, RunBudget: clonePtr(w.RunBudget), RunCostGroup: s.runCostWorkerLocked(w).costGroup(),
		}
		if repository.Worktree != nil {
			entry.Worktree = &Worktree{CommonDir: repository.Worktree.CommonDir}
		}
		workers = append(workers, entry)
	}
	return workers
}
