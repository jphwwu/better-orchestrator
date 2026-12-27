package core

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"slices"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type RunCostReport struct {
	AdoptedChanges    map[string]CostSum `json:"adopted_changes,omitempty"`
	Aborted           *CostSum           `json:"aborted,omitempty"`
	Unassigned        *CostSum           `json:"unassigned,omitempty"`
	RunID             string             `json:"run_id,omitempty"`
	Label             string             `json:"run_label,omitempty"`
	OwnerLabel        string             `json:"owner_label,omitempty"`
	Full              CostSum            `json:"full"`
	Visible           CostSum            `json:"visible"`
	ByStep            map[string]CostSum `json:"by_step,omitempty"`
	LargestCreditStep string             `json:"largest_credit_step,omitempty"`
	Budget            *RunBudgetStatus   `json:"budget,omitempty"`
}

// costGroup identifies a run in an inspection response without exposing
// the conversation ID through the coordinator socket.
func (w Worker) costGroup() string {
	if w.RunBudget != nil {
		return fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%q run %q", w.OwnerID, w.RunBudget.RunID)))
	}
	if w.RunLabel != "" {
		return fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%q label %q", w.OwnerID, w.RunLabel)))
	}
	return ""
}

// Reviews and verifiers use the writer's label and the reviewed request's owner.
func (s *Service) runCostWorkerLocked(w Worker) Worker {
	if w.RunBudget == nil {
		if parent := s.requests[w.ReviewOf]; parent != nil {
			if writer := s.requestWorkerLocked(parent.request); writer.ID != "" {
				return s.runCostRequestWorkerLocked(writer, parent.request)
			}
		}
	}
	return w
}

func (s *Service) runCostRequestWorkerLocked(scope Worker, r Request) Worker {
	if scope.RunBudget != nil || scope.ID != r.WorkerID {
		return scope
	}
	if root := s.requests[r.CorrectionRootID]; root != nil && root.request.WorkerID == r.WorkerID {
		r = root.request
	}
	if owner := cmp.Or(r.costOwner, scope.legacyCostOwner); owner != nil && owner.OwnerID != scope.OwnerID {
		scope.WorkerOwner = *owner
	}
	return scope
}

func (s *Service) projectRunCostGroupLocked(w Worker, r Request) string {
	group := s.runCostRequestWorkerLocked(s.runCostWorkerLocked(w), r).costGroup()
	if group == w.RunCostGroup {
		return ""
	}
	return group
}

type runCostParts struct {
	parts []costPart
	roots int
}

func (p *runCostParts) add(w Worker, r Request) {
	p.parts = append(p.parts, costPart{requestID: r.RequestID, kind: paidStep(w, r), record: r.costForSum()})
	if w.ReviewOf == "" && r.CorrectionRootID == "" && (r.Review == nil || r.Review.WriterRequestID == r.RequestID) {
		p.roots++
	}
}

func (p runCostParts) total() CostSum {
	slices.SortFunc(p.parts, func(a, b costPart) int {
		return cmp.Compare(a.requestID, b.requestID)
	})
	sum := sumCosts(p.parts)
	sum.Requests = p.roots
	sum.Summary = sum.summary()
	return sum
}

type runCostBucket struct {
	worker        Worker
	full, visible runCostParts
}

func (s *Service) runCostReportsLocked(visible []Worker, owner string, all bool) map[string]RunCostReport {
	return s.summarizeRunCostsLocked(s.runCostBucketsLocked(visible, owner, all))
}

func (s *Service) runCostBucketsLocked(visible []Worker, owner string, all bool) map[string]*runCostBucket {
	shown := make(map[string]bool, len(visible))
	for _, w := range visible {
		shown[w.ID] = true
	}

	byRun := make(map[string]*runCostBucket)
	counted := make(map[string]bool)
	addWorker := func(w Worker) {
		scope := s.runCostWorkerLocked(w)
		for _, id := range w.RequestIDs {
			r := s.requests[id]
			if r == nil || counted[id] || r.request.WorkerID != w.ID {
				continue
			}
			member := s.runCostRequestWorkerLocked(scope, r.request)
			if !all && owner != "" && member.OwnerID != owner {
				continue
			}
			group := member.costGroup()
			if group == "" {
				continue
			}
			bucket := byRun[group]
			if bucket == nil {
				bucket = &runCostBucket{worker: member}
				byRun[group] = bucket
			}
			counted[id] = true
			bucket.full.add(w, r.request)
			if shown[w.ID] {
				bucket.visible.add(w, r.request)
			}
		}
	}

	for _, run := range s.workers {
		addWorker(run.worker)
	}
	for _, w := range s.failedStarts {
		addWorker(w)
	}
	return byRun
}

func (s *Service) summarizeRunCostsLocked(byRun map[string]*runCostBucket) map[string]RunCostReport {
	if len(byRun) == 0 {
		return nil
	}
	reports := make(map[string]RunCostReport, len(byRun))
	for group, bucket := range byRun {
		w := bucket.worker
		report := RunCostReport{
			Label: w.RunLabel, OwnerLabel: w.OwnerLabel, Full: bucket.full.total(), Visible: bucket.visible.total(),
		}
		report.ByStep, report.LargestCreditStep = costsByStep(bucket.full.parts)
		if w.RunBudget != nil {
			report.RunID = w.RunBudget.RunID
			position := s.budgetPositionLocked(w.OwnerID, *w.RunBudget)
			report.Budget = &position.status
		}
		reports[group] = report
	}
	return reports
}

// VisibleRunCost recomputes the selection of a snapshot after a local filter,
// such as the TUI's repository scope. Full costs come from RunCostReports.
func (s Snapshot) VisibleRunCost(group string) CostSum {
	var selected runCostParts
	counted := make(map[string]bool)
	for _, w := range s.Workers {
		for _, id := range w.RequestIDs {
			if r, ok := s.Requests[id]; ok && !counted[id] && r.WorkerID == w.ID && cmp.Or(r.RunCostGroup, w.RunCostGroup) == group {
				counted[id] = true
				selected.add(w, r)
			}
		}
	}
	return selected.total()
}

// Old readers keyed by label can only display an unambiguous label.
func legacyRunCosts(reports map[string]RunCostReport) map[string]CostSum {
	if len(reports) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(reports))
	costs := make(map[string]CostSum, len(reports))
	for _, report := range reports {
		label := report.Label
		if label == "" {
			continue
		}
		if seen[label] {
			delete(costs, label)
		} else {
			costs[label] = report.Full
			seen[label] = true
		}
	}
	return costs
}

func paidStep(w Worker, r Request) string {
	switch {
	case w.ReviewOf != "" && w.Kind == "verifier":
		return costKindVerifier
	case w.ReviewOf != "" || w.Role == readOnly && w.Kind == "reviewer":
		return costKindReview
	case r.CorrectionRootID != "":
		return costKindCorrection
	case w.Role == writing:
		return "writing"
	default:
		return "read-only"
	}
}

// Compare like units only, and only when every start reported its exact
// credits. A tie, a missing counter or a mix of runtimes has no winner.
func costsByStep(parts []costPart) (map[string]CostSum, string) {
	groups := make(map[string][]costPart)
	exact := true
	for _, part := range parts {
		groups[part.kind] = append(groups[part.kind], part)
		c := part.record
		if c == nil || c.Runtime != RuntimeCopilot || c.Credits == nil || !c.Credits.Measured || c.Credits.State != worker.CreditsExact || c.Credits.NanoAIU == nil {
			exact = false
		}
	}
	result := make(map[string]CostSum, len(groups))
	var largest string
	var highest int64
	for kind, group := range groups {
		sum := sumCosts(group)
		sum.Summary = sum.summary()
		result[kind] = sum
		if !exact {
			continue
		}
		for _, unit := range sum.Units {
			if unit.Kind != costCredits {
				continue
			}
			amount := *unit.Credits.NanoAIU
			if amount > highest {
				highest, largest = amount, kind
			} else if amount == highest {
				largest = ""
			}
		}
	}
	return result, largest
}

func nextPaidStep(w Worker, r Request) string {
	if w.Role != writing || w.Closed || w.WorktreeRemoved || w.WorktreeHold != "" || r.Status != completed {
		return ""
	}
	if r.Check.blocksReview() || r.Review != nil && r.Review.Status == reviewFindings {
		return costKindCorrection
	}
	if w.ProjectOnly || r.Review != nil && r.Review.Status == reviewPending {
		return ""
	}
	return costKindReview
}
