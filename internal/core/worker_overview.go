package core

import (
	"slices"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// WorkerOverview contains the display and filter inputs for ps. The wire
// types explicitly list the fields that can leave the service on this route.
type WorkerOverview struct {
	Workers       []overviewWorker           `json:"workers"`
	Requests      map[string]overviewRequest `json:"requests,omitempty"`
	ClosedWorkers []overviewWorker           `json:"closed_workers,omitempty"`
	RunGroups     map[string]string          `json:"run_groups,omitempty"`
	RunCosts      map[string]string          `json:"run_costs,omitempty"`
}

type overviewWorker struct {
	ID              string            `json:"id"`
	Name            string            `json:"name,omitempty"`
	RunCostGroup    string            `json:"run_cost_group,omitempty"`
	RunLabel        string            `json:"run_label,omitempty"`
	OwnerID         string            `json:"owner_id,omitempty"`
	Repository      string            `json:"repository,omitempty"`
	CommonDir       string            `json:"common_dir,omitempty"`
	Runtime         Runtime           `json:"runtime,omitempty"`
	Model           string            `json:"model,omitempty"`
	Status          string            `json:"status,omitempty"`
	Role            string            `json:"role,omitempty"`
	Commit          worker.CommitMode `json:"commit,omitempty"`
	Closed          bool              `json:"closed,omitempty"`
	ReviewOf        string            `json:"review_of,omitempty"`
	LatestRequestID string            `json:"latest_request_id,omitempty"`
	RequestIDs      []string          `json:"request_ids,omitempty"`
	Stalled         bool              `json:"stalled,omitempty"`
	SilenceSeconds  *int              `json:"silence_seconds,omitempty"`
	HeavySlotUsage  *int              `json:"heavy_slot_usage,omitempty"`
	Credits         *worker.Credits   `json:"credits,omitempty"`
}

type overviewRequest struct {
	WorkerID        string    `json:"worker_id"`
	Status          string    `json:"status"`
	StartedAt       time.Time `json:"started_at,omitzero"`
	FinishedAt      time.Time `json:"finished_at,omitzero"`
	ResultRead      bool      `json:"result_read,omitempty"`
	PendingApproval bool      `json:"pending_approval,omitempty"`
	PendingQuestion bool      `json:"pending_question,omitempty"`
	CheckStatus     string    `json:"check_status,omitempty"`
	Commits         *int      `json:"commits,omitempty"`
	WorktreeOutcome string    `json:"worktree_outcome,omitempty"`
	WIPCommit       string    `json:"wip_commit,omitempty"`
}

// WorkerOverview reads one consistent view without materializing full
// requests, refreshing quotas, or observing the TUI's revision stream.
func (s *Service) WorkerOverview(label string) WorkerOverview {
	s.mu.Lock()
	defer s.mu.Unlock()

	view := WorkerOverview{Workers: make([]overviewWorker, 0), Requests: make(map[string]overviewRequest)}
	for _, run := range s.workers {
		w := run.worker
		w.RunCostGroup = s.runCostWorkerLocked(w).costGroup()
		if w.Closed && run.hasStopped() {
			continue
		}
		if run.active != nil {
			w.Stalled = s.stallLocked(run, run.active)
			w.ModelSilence = s.modelSilenceLocked(run, run.active)
		}
		w.HeavySlot = s.heavySlotStatusLocked(run)
		if latest := s.requests[w.LatestRequestID]; latest != nil {
			w.LatestRequestCost = latest.request.Cost
		}
		if w.Closed {
			w.Status = "closing"
		}
		view.Workers = append(view.Workers, summarizeOverviewWorker(w))
		for _, id := range w.RequestIDs {
			if request := s.requests[id]; request != nil {
				view.Requests[id] = summarizeOverviewRequest(request.request)
			}
		}
	}

	if label = workerLabel(label); label != "" {
		for _, w := range s.closedWorkersForRunLocked(label) {
			view.ClosedWorkers = append(view.ClosedWorkers, overviewWorkerLocation(w))
		}
	}
	reports := s.runCostReportsLocked(nil, "", true)
	view.addCostGroups(reports, label)
	for run, sum := range legacyRunCosts(reports) {
		if label == "" || run == label {
			if view.RunCosts == nil {
				view.RunCosts = make(map[string]string)
			}
			view.RunCosts[run] = sum.Summary
		}
	}
	return view
}

// Select cost reports by worker membership. A group's report label can differ
// from its members' labels, including after a rename.
func (view *WorkerOverview) addCostGroups(reports map[string]RunCostReport, label string) {
	for _, workers := range [][]overviewWorker{view.Workers, view.ClosedWorkers} {
		for _, w := range workers {
			if label != "" && w.RunLabel != label {
				continue
			}
			if report, ok := reports[w.RunCostGroup]; ok {
				if view.RunGroups == nil {
					view.RunGroups = make(map[string]string)
				}
				view.RunGroups[w.RunCostGroup] = report.Full.Summary
			}
		}
	}
}

// WorkerOverview projects a legacy snapshot so a ps caller can release its
// full history as soon as the response has been read.
func (data Snapshot) WorkerOverview() WorkerOverview {
	view := WorkerOverview{
		Workers:       make([]overviewWorker, 0, len(data.Workers)),
		Requests:      make(map[string]overviewRequest, len(data.Requests)),
		ClosedWorkers: make([]overviewWorker, 0, len(data.ClosedWorkers)),
		RunCosts:      make(map[string]string, len(data.RunCosts)),
	}
	for _, w := range data.Workers {
		view.Workers = append(view.Workers, summarizeOverviewWorker(w))
	}
	for _, w := range data.ClosedWorkers {
		view.ClosedWorkers = append(view.ClosedWorkers, overviewWorkerLocation(w))
	}
	for id, r := range data.Requests {
		view.Requests[id] = summarizeOverviewRequest(r)
	}
	view.addCostGroups(data.RunCostReports, "")
	for label, sum := range data.RunCosts {
		view.RunCosts[label] = sum.Summary
	}
	return view
}

func summarizeOverviewWorker(w Worker) overviewWorker {
	row := overviewWorkerLocation(w)
	row.Name, row.Runtime, row.Model = w.DisplayName(), w.Runtime.orDefault(), w.EffectiveModel
	if row.Model == "" && w.Usage != nil {
		row.Model = w.Usage.EffectiveModel
	}
	if row.Model == "" {
		row.Model = w.Model
	}
	row.Status, row.Role, row.Commit, row.Closed = w.Status, w.Role, w.Commit, w.Closed
	row.ReviewOf, row.LatestRequestID, row.RequestIDs = w.ReviewOf, w.LatestRequestID, slices.Clone(w.RequestIDs)
	if stall := w.Stalled; stall != nil {
		row.Stalled, row.SilenceSeconds = true, clonePtr(&stall.Seconds)
	} else if silence := w.ModelSilence; silence != nil {
		row.SilenceSeconds = clonePtr(&silence.Seconds)
	}
	if slot := w.HeavySlot; slot != nil && slot.Waiting {
		row.HeavySlotUsage = clonePtr(&slot.Running)
	}
	if cost := w.LatestRequestCost; cost != nil {
		row.Credits = cost.Credits.Clone()
	}
	return row
}

func overviewWorkerLocation(w Worker) overviewWorker {
	row := overviewWorker{ID: w.ID, RunCostGroup: w.RunCostGroup, Repository: w.Repository, OwnerID: w.OwnerID, RunLabel: w.RunLabel}
	if w.Worktree != nil {
		row.CommonDir = w.Worktree.CommonDir
	}
	return row
}

// HasPendingApproval and HasPendingQuestion describe the request itself.
// A queued request must not inherit another request's pending decision.
func (r Request) HasPendingApproval() bool {
	return slices.ContainsFunc(r.Approvals, func(a Approval) bool { return a.State == "pending" })
}

func (r Request) HasPendingQuestion() bool {
	return slices.ContainsFunc(r.Questions, func(q Question) bool { return q.State == "pending" })
}

func summarizeOverviewRequest(r Request) overviewRequest {
	row := overviewRequest{
		WorkerID: r.WorkerID, Status: r.Status, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt,
		ResultRead: r.ResultRead, Commits: clonePtr(r.Commits), WorktreeOutcome: r.WorktreeOutcome,
		WIPCommit:       r.WIPCommit,
		PendingApproval: r.HasPendingApproval(),
		PendingQuestion: r.HasPendingQuestion(),
	}
	if r.Check != nil {
		row.CheckStatus = r.Check.Status
	}
	return row
}

// Snapshot supplies the inputs to the existing ps renderer, which also
// accepts legacy full snapshots.
func (view WorkerOverview) Snapshot() Snapshot {
	data := Snapshot{
		Workers:       make([]Worker, 0, len(view.Workers)),
		Requests:      make(map[string]Request, len(view.Requests)),
		ClosedWorkers: make([]Worker, 0, len(view.ClosedWorkers)),
		RunCosts:      make(map[string]CostSum, len(view.RunCosts)),
	}
	for _, row := range view.Workers {
		data.Workers = append(data.Workers, row.worker())
	}
	for _, row := range view.ClosedWorkers {
		data.ClosedWorkers = append(data.ClosedWorkers, row.worker())
	}
	for id, row := range view.Requests {
		r := Request{
			Receipt: Receipt{RequestID: id, WorkerID: row.WorkerID}, Status: row.Status,
			StartedAt: row.StartedAt, FinishedAt: row.FinishedAt, ResultRead: row.ResultRead,
			RequestWorktreeOutcome: RequestWorktreeOutcome{Commits: row.Commits, WorktreeOutcome: row.WorktreeOutcome},
			WIPCommit:              row.WIPCommit,
		}
		if row.CheckStatus != "" {
			r.Check = &CheckRun{Status: row.CheckStatus}
		}
		if row.PendingApproval {
			r.Approvals = []Approval{{State: "pending"}}
		}
		if row.PendingQuestion {
			r.Questions = []Question{{State: "pending"}}
		}
		data.Requests[id] = r
	}
	if len(view.RunGroups) > 0 {
		data.RunCostReports = make(map[string]RunCostReport, len(view.RunGroups))
		for id, summary := range view.RunGroups {
			data.RunCostReports[id] = RunCostReport{Full: CostSum{Summary: summary}}
		}
	}
	for label, summary := range view.RunCosts {
		data.RunCosts[label] = CostSum{Summary: summary}
	}
	return data
}

func (row overviewWorker) worker() Worker {
	w := Worker{
		ID: row.ID, RunCostGroup: row.RunCostGroup, WorkerIdentity: WorkerIdentity{Name: row.Name, RunLabel: row.RunLabel},
		Repository: row.Repository, WorkerOwner: WorkerOwner{OwnerID: row.OwnerID},
		Runtime: row.Runtime, EffectiveModel: row.Model, Status: row.Status, Role: row.Role,
		StartPolicy: worker.StartPolicy{Commit: row.Commit}, Closed: row.Closed, ReviewOf: row.ReviewOf,
		LatestRequestID: row.LatestRequestID, RequestIDs: row.RequestIDs,
	}
	if row.CommonDir != "" {
		w.Worktree = &Worktree{CommonDir: row.CommonDir}
	}
	if row.SilenceSeconds != nil {
		if row.Stalled {
			w.Stalled = &Stall{Seconds: *row.SilenceSeconds}
		} else {
			w.ModelSilence = &ModelSilence{Seconds: *row.SilenceSeconds}
		}
	}
	if row.HeavySlotUsage != nil {
		w.HeavySlot = &HeavySlotStatus{Waiting: true, Running: *row.HeavySlotUsage}
	}
	if row.Credits != nil {
		w.LatestRequestCost = &CostRecord{Credits: row.Credits}
	}
	return w
}
