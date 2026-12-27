package core

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// RunBudget sets the admission budget shared by the same owner and run ID.
// Amounts use the Copilot CLI counter's smallest unit. ReserveNanoAIU is
// the amount to set aside per start; it does not change max_credits.
type RunBudget struct {
	RunID          string `json:"run_id" jsonschema:"Stable ID within your conversation, independent of the run label"`
	LimitNanoAIU   int64  `json:"limit_nano_aiu" jsonschema:"Run-wide AI credit limit in billionths of a credit"`
	ReserveNanoAIU int64  `json:"reserve_nano_aiu" jsonschema:"AI credits to reserve before each paid start in billionths of a credit"`
}

func (b RunBudget) valid() bool {
	return b.RunID != "" && len(b.RunID) <= 128 && workerLabel(b.RunID) == b.RunID &&
		b.LimitNanoAIU > 0 && b.ReserveNanoAIU > 0 && b.ReserveNanoAIU <= b.LimitNanoAIU
}

func (i StartInput) budgetOwner() string {
	if i.RunBudget != nil {
		return i.WorkerOwner.OwnerID
	}
	return ""
}

func (i StartInput) validateRunBudget() error {
	if i.RunBudget == nil {
		return nil
	}
	switch {
	case !i.RunBudget.valid():
		return errors.New("run_budget requires a stable run_id and 0 < reserve_nano_aiu <= limit_nano_aiu")
	case i.budgetOwner() == "":
		return errors.New("run_budget requires a recognized conversation")
	case strings.TrimSpace(i.SubmissionID) == "" && i.restartOf == "":
		return errors.New("run_budget requires a submission_id for safe replay")
	default:
		return nil
	}
}

func checkBudgetSubmit(w Worker, input SubmitInput, sender Sender) error {
	if w.RunBudget == nil || sender == User {
		return nil
	}
	if cmp.Or(input.WorkerOwner.OwnerID, input.BudgetOwnerID) != w.OwnerID {
		return errors.New("a budgeted worker belongs to the conversation that started it")
	}
	if strings.TrimSpace(input.SubmissionID) == "" {
		return errors.New("a budgeted follow-up requires a submission_id for safe replay")
	}
	return nil
}

const budgetStartsFile = "run-budget-starts.json"

// A durable entry is written before a runtime can act. Its request ID is
// never reused. Ended records can reconcile against later usage for that ID;
// missing records and starts interrupted before Ended stay uncertain.
type budgetStart struct {
	Owner    string    `json:"owner"`
	WorkerID string    `json:"worker_id"`
	Budget   RunBudget `json:"budget"`
	Runtime  Runtime   `json:"runtime"`
	Ended    bool      `json:"ended,omitempty"`
}

func (s *Service) restoreBudgetStarts() {
	data, err := readPrivateFile(filepath.Join(s.stateDir, budgetStartsFile), bundleFileLimit)
	if errors.Is(err, os.ErrNotExist) {
		for _, run := range s.workers {
			if run.worker.RunBudget != nil {
				s.budgetError = errors.New("run budget ledger is missing")
				return
			}
		}
		for _, w := range s.failedStarts {
			if w.RunBudget != nil {
				s.budgetError = errors.New("run budget ledger is missing")
				return
			}
		}
		return
	}
	if err == nil {
		err = json.Unmarshal(data, &s.budgetStarts)
	}
	if err != nil {
		s.budgetError = fmt.Errorf("run budget ledger is unreadable: %w", err)
		return
	}
	if s.budgetStarts == nil {
		s.budgetError = errors.New("run budget ledger has no start map")
		return
	}
	for id, entry := range s.budgetStarts {
		if !strings.HasPrefix(id, "request_") || entry.Owner == "" || entry.WorkerID == "" || !entry.Budget.valid() || entry.Runtime == "" {
			s.budgetError = errors.New("run budget ledger has an invalid entry")
			return
		}
	}
}

func (s *Service) saveBudgetStartsLocked(next map[string]budgetStart) error {
	if err := s.writeState(budgetStartsFile, next); err != nil {
		return fmt.Errorf("record run budget ledger: %w", err)
	}
	if err := syncHistoryDir(s.stateDir); err != nil {
		// The rename may survive. Block this process until the ledger is
		// reloaded; no runtime starts on an uncertain persistence result.
		s.budgetError = fmt.Errorf("sync run budget ledger: %w", err)
		return s.budgetError
	}
	s.budgetStarts = next
	return nil
}

func (s *Service) checkBudgetMembershipLocked(w Worker) error {
	b := w.RunBudget
	if b == nil {
		return nil
	}
	if s.budgetError != nil {
		return s.budgetError
	}
	if w.OwnerID == "" || !b.valid() {
		return errors.New("invalid run budget membership")
	}
	for _, run := range s.workers {
		other := run.worker.RunBudget
		if run.worker.OwnerID == w.OwnerID && other != nil && other.RunID == b.RunID && other.LimitNanoAIU != b.LimitNanoAIU {
			return errors.New("the run budget limit is already set for this owner and run ID")
		}
	}
	for _, failed := range s.failedStarts {
		if other := failed.RunBudget; failed.OwnerID == w.OwnerID && other != nil && other.RunID == b.RunID && other.LimitNanoAIU != b.LimitNanoAIU {
			return errors.New("the run budget limit is already set for this owner and run ID")
		}
	}
	for _, entry := range s.budgetStarts {
		if entry.Owner == w.OwnerID && entry.Budget.RunID == b.RunID && entry.Budget.LimitNanoAIU != b.LimitNanoAIU {
			return errors.New("the run budget limit is already recorded for this owner and run ID")
		}
	}
	if s.budgetStarts == nil {
		return s.saveBudgetStartsLocked(make(map[string]budgetStart))
	}
	return nil
}

// RunBudgetStatus reports the cost known so far and the pending liability.
// Remaining is absent when a start has no reconciled measurement or live
// reservation. Spent is absent until at least one measurement exists.
type RunBudgetStatus struct {
	LimitNanoAIU     int64  `json:"limit_nano_aiu"`
	SpentNanoAIU     *int64 `json:"spent_nano_aiu,omitempty"`
	ReservedNanoAIU  int64  `json:"reserved_nano_aiu"`
	RemainingNanoAIU *int64 `json:"remaining_nano_aiu,omitempty"`
	UnknownStarts    int    `json:"unknown_starts"`
	Error            string `json:"error,omitempty"`
}

type budgetReading struct {
	amount int64
	known  bool
	live   bool
	ended  bool
}

type budgetPosition struct {
	status   RunBudgetStatus
	readings map[string]budgetReading
}

func addNanoAIU(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

func (s *Service) budgetPositionLocked(owner string, b RunBudget) budgetPosition {
	p := budgetPosition{
		status:   RunBudgetStatus{LimitNanoAIU: b.LimitNanoAIU},
		readings: make(map[string]budgetReading),
	}
	if s.budgetError != nil {
		p.status.Error = s.budgetError.Error()
		return p
	}
	var spent int64
	var measured bool
	for id, entry := range s.budgetStarts {
		if entry.Owner != owner || entry.Budget.RunID != b.RunID {
			continue
		}
		reading := budgetReading{ended: entry.Ended}
		if r := s.requests[id]; r != nil && r.request.WorkerID == entry.WorkerID && !s.setAside[entry.WorkerID] {
			reading.live = r.budgetReserved && !r.budgetMeterError && !r.budgetReturned && !r.request.finished()
			if cost := r.request.Cost; entry.Runtime == RuntimeCopilot && cost != nil && cost.Credits != nil {
				credits := cost.Credits
				if credits.State == worker.CreditsUnavailable || r.budgetMeterError {
					reading.live = false
				}
				if credits.NanoAIU != nil && *credits.NanoAIU >= 0 {
					reading.amount = *credits.NanoAIU
					reading.known = credits.Measured && credits.State == worker.CreditsExact && !r.budgetMeterError
				}
			}
		}
		p.readings[id] = reading
		if reading.ended && reading.known {
			spent = addNanoAIU(spent, reading.amount)
			measured = true
			continue
		}
		p.status.ReservedNanoAIU = addNanoAIU(p.status.ReservedNanoAIU, max(entry.Budget.ReserveNanoAIU, reading.amount))
		if !reading.live || entry.Runtime != RuntimeCopilot {
			p.status.UnknownStarts++
		}
	}
	if measured {
		p.status.SpentNanoAIU = &spent
	}
	if p.status.UnknownStarts == 0 {
		remaining := max(int64(0), b.LimitNanoAIU-addNanoAIU(spent, p.status.ReservedNanoAIU))
		p.status.RemainingNanoAIU = &remaining
	}
	return p
}

func (p budgetPosition) refusal(w Worker) string {
	switch {
	case w.Runtime != RuntimeCopilot:
		return fmt.Sprintf("%s has no reconciled AI credit counter", w.Runtime.Label())
	case p.status.RemainingNanoAIU == nil:
		return fmt.Sprintf("%d prior starts have unknown cost", p.status.UnknownStarts)
	case *p.status.RemainingNanoAIU < w.RunBudget.ReserveNanoAIU:
		return fmt.Sprintf("%d nano-AIU available, %d needed for this reservation", *p.status.RemainingNanoAIU, w.RunBudget.ReserveNanoAIU)
	default:
		return ""
	}
}

func (s *Service) reserveRunStart(run *workerRun, request *requestRun) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	w := run.worker
	if w.RunBudget == nil {
		return nil
	}
	if err := s.waitContextError(request.cancelContext); err != nil || request.budgetReserved {
		return err
	}
	if err := s.checkBudgetMembershipLocked(w); err != nil {
		return err
	}
	id := request.request.RequestID
	if _, exists := s.budgetStarts[id]; exists {
		return errors.New("paid start outcome is unknown; its reservation is already recorded")
	}

	p := s.budgetPositionLocked(w.OwnerID, *w.RunBudget)
	if reason := p.refusal(w); reason != "" {
		return s.awaitBudgetDecisionLocked(run, request, p, reason)
	}
	return s.recordBudgetStartLocked(w, request)
}

func (s *Service) recordBudgetStartLocked(w Worker, request *requestRun) error {
	id := request.request.RequestID
	if _, exists := s.budgetStarts[id]; exists {
		return errors.New("paid start already reserved")
	}
	next := maps.Clone(s.budgetStarts)
	next[id] = budgetStart{Owner: w.OwnerID, WorkerID: w.ID, Runtime: w.Runtime, Budget: *w.RunBudget}
	if err := s.saveBudgetStartsLocked(next); err != nil {
		return err
	}
	request.budgetReserved = true
	return nil
}

// The existing user approval channel carries the decision. Inspection never
// answers it. Commit the reservation under the same lock as the comparison
// with the budget shown to the user.
func (s *Service) awaitBudgetDecisionLocked(run *workerRun, request *requestRun, position budgetPosition, reason string) error {
	w := run.worker
	id := request.request.RequestID
	observer := s.approvalObserver(run, request)
	result := make(chan error, 1)
	operation := runtime.Operation{
		ItemID: id, Kind: "run budget", Purpose: fmt.Sprintf("Start %s %s in run %q. Budget check: %s.", paidStep(w, request.request), id, w.RunBudget.RunID, reason),
		Rights: fmt.Sprintf("Allow one paid start with a reservation of %d nano-AIU. Run limit %d nano-AIU, %d reserved, %d unknown starts. Running calls can exceed the limit.", w.RunBudget.ReserveNanoAIU, position.status.LimitNanoAIU, position.status.ReservedNanoAIU, position.status.UnknownStarts),
	}
	s.mu.Unlock()
	observer.Pending(id, operation, func(decision runtime.Decision) error {
		err := errors.New("run budget start denied")
		if decision == runtime.AllowOnce {
			switch {
			case s.waitContextError(request.cancelContext) != nil:
				err = errors.New("run budget start no longer pending")
			case !reflect.DeepEqual(position, s.budgetPositionLocked(w.OwnerID, *w.RunBudget)):
				err = errors.New("run budget changed while approval was pending; retry the request for a new decision")
			default:
				err = s.recordBudgetStartLocked(w, request)
			}
		}
		result <- err
		if decision == runtime.AllowOnce {
			return err
		}
		return nil
	})
	var err error
	select {
	case err = <-result:
	case <-request.cancelContext.Done():
		err = request.cancelContext.Err()
	case <-s.context.Done():
		err = s.context.Err()
	}
	observer.Resolved(id)
	s.mu.Lock()
	if err == nil {
		err = s.waitContextError(request.cancelContext)
	}
	return err
}

// If a late reading cannot be recorded, the last exact amount may be
// stale. Rebind the reservation before another admission can use it.
func (s *Service) budgetMeterFailedLocked(request *requestRun) {
	if !request.budgetReserved {
		return
	}
	request.budgetMeterError = true
	id := request.request.RequestID
	entry := s.budgetStarts[id]
	if !entry.Ended {
		return
	}
	entry.Ended = false
	next := maps.Clone(s.budgetStarts)
	next[id] = entry
	if err := s.saveBudgetStartsLocked(next); err != nil {
		s.budgetError = err
	}
}

func (s *Service) finishBudgetStart(request *requestRun, settled bool) {
	if !request.budgetReserved {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	request.budgetReturned = true
	if !settled || request.budgetMeterError || s.context.Err() != nil || request.isCanceled() {
		return
	}
	id := request.request.RequestID
	entry := s.budgetStarts[id]
	if entry.Ended {
		return
	}
	entry.Ended = true
	next := maps.Clone(s.budgetStarts)
	next[id] = entry
	if err := s.saveBudgetStartsLocked(next); err != nil {
		s.budgetError = err
	}
}
