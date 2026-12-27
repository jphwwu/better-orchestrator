package core

import (
	"fmt"
	"strings"
)

// ListWorkerCosts projects the caller's manual takeovers onto one consistent
// snapshot. A green check, closed worker or acknowledgment proves no takeover.
// Each group names a completed writer followed by any other contributing
// requests, including discarded attempts, from the same owner's run.
func (s *Service) ListWorkerCosts(owner string, all bool, changes []string) (WorkerList, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.listWorkersLocked(owner, all)
	buckets := s.runCostBucketsLocked(list.Workers, owner, all)
	runs := make(map[string]string)
	for group, bucket := range buckets {
		for _, part := range bucket.full.parts {
			runs[part.requestID] = group
		}
	}
	assigned := make(map[string]string)
	for _, change := range changes {
		ids := strings.Split(change, ",")
		target := ids[0]
		group := runs[target]
		if group == "" {
			return WorkerList{}, fmt.Errorf("no run for adopted request %q in this selection", target)
		}
		writer := s.requests[target].request
		if writer.Status != completed || s.requestWorkerLocked(writer).Role != writing {
			return WorkerList{}, fmt.Errorf("adopted request %q must be a completed writing request", target)
		}
		for _, id := range ids {
			if runs[id] != group {
				return WorkerList{}, fmt.Errorf("request %q is missing or belongs to a different run", id)
			}
			r := s.requests[id].request
			if !r.finished() {
				return WorkerList{}, fmt.Errorf("request %q is still running", id)
			}
			if r.CorrectionRootID != "" {
				id = r.CorrectionRootID
			}
			for _, part := range s.costPartsLocked(id) {
				if runs[part.requestID] != group || assigned[part.requestID] != "" {
					return WorkerList{}, fmt.Errorf("request %q is outside the run or already assigned", part.requestID)
				}
				assigned[part.requestID] = target
			}
		}
	}
	list.RunCostReports = s.summarizeRunCostsLocked(buckets)
	for group, bucket := range buckets {
		report := list.RunCostReports[group]
		var unassigned, aborted []costPart
		adopted := make(map[string][]costPart)
		for _, part := range bucket.full.parts {
			status := s.requests[part.requestID].request.Status
			if target := assigned[part.requestID]; target != "" {
				adopted[target] = append(adopted[target], part)
			} else if status == canceled || status == failed || status == interrupted {
				aborted = append(aborted, part)
			} else {
				unassigned = append(unassigned, part)
			}
		}
		report.Aborted = changeSum(aborted)
		report.Unassigned = changeSum(unassigned)
		report.AdoptedChanges = make(map[string]CostSum, len(adopted))
		for id, parts := range adopted {
			report.AdoptedChanges[id] = *changeSum(parts)
		}
		list.RunCostReports[group] = report
	}
	return list, nil
}

// Preserve the charge IDs, including those added by a correction loop, so
// the caller can reconcile the partition with the underlying measurements.
func changeSum(parts []costPart) *CostSum {
	if len(parts) == 0 {
		return nil
	}
	sum := sumCosts(parts)
	sum.Summary = sum.summary()
	for _, part := range parts {
		sum.Includes = append(sum.Includes, CostInclude{RequestID: part.requestID, Kind: part.kind})
	}
	return &sum
}
