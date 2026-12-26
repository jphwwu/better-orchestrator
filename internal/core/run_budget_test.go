package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func budgetTestService(t *testing.T, dir string, backend *costBackend) *Service {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	s := newService(ctx, dir, "", "")
	registry := worker.NewRegistry()
	registry.Register(worker.Runtime(RuntimeCopilot), backend)
	registry.Register(worker.Codex, backend)
	s.backends = registry
	t.Cleanup(func() {
		cancel()
		s.WaitForShutdown()
	})
	if err := s.restore(); err != nil {
		t.Fatal(err)
	}
	s.restoreBudgetStarts()
	return s
}

func budgetTestInput(t *testing.T) StartInput {
	t.Helper()
	return StartInput{
		Repository: initStartupTestRepository(t), Task: "Use the fake", Runtime: RuntimeCopilot,
		SubmissionID: "first", WorkerOwner: WorkerOwner{OwnerID: "owner-a"}, RunLabel: "Release",
		RunBudget: &RunBudget{RunID: "release-1", LimitNanoAIU: 10, ReserveNanoAIU: 10},
	}
}

func budgetTestTurn(t *testing.T, turns <-chan worker.Request) worker.Request {
	t.Helper()
	select {
	case req := <-turns:
		return req
	case <-time.After(4 * time.Second):
		t.Fatal("the fake runtime received no request")
		return worker.Request{}
	}
}

func budgetTestApproval(t *testing.T, s *Service, id string) Approval {
	t.Helper()
	timer := time.NewTimer(4 * time.Second)
	defer timer.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		status, err := s.Status(id)
		if err != nil {
			t.Fatal(err)
		}
		for _, approval := range status.Approvals {
			if approval.Kind == "run budget" && approval.State == "pending" {
				return approval
			}
		}
		select {
		case <-timer.C:
			t.Fatalf("no pending budget decision for %s: %+v", id, status)
		case <-tick.C:
		}
	}
}

func budgetTestWait(t *testing.T, s *Service, id string) Request {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	r, err := s.Wait(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func syntheticBudgetCredit(req worker.Request, amount int64) error {
	reportFinal(req, 2, 1)
	return req.RecordCopilotCredits("fake-session", worker.SessionCredits{}, worker.RequestUsage{
		Credits: &worker.Credits{Measured: true, State: worker.CreditsExact, NanoAIU: &amount},
	})
}

func TestRunBudgetReservesOnceAcrossConcurrentCoordinators(t *testing.T) {
	turns := make(chan worker.Request, 3)
	release := make(chan struct{})
	backend := &costBackend{script: func(_ int, req worker.Request) (string, error) {
		turns <- req
		select {
		case <-release:
			return "done", syntheticBudgetCredit(req, 8)
		case <-req.Service.Done():
			return "", req.Service.Err()
		}
	}}
	s := budgetTestService(t, t.TempDir(), backend)
	input := budgetTestInput(t)
	first := make(chan Receipt, 2)
	failures := make(chan error, 2)
	begin := make(chan struct{})
	for _, id := range []string{"a", "b"} {
		go func() {
			copy := input
			copy.SubmissionID = id
			<-begin
			receipt, err := s.Start(copy)
			first <- receipt
			failures <- err
		}()
	}
	close(begin)
	one, two := <-first, <-first
	for range 2 {
		if err := <-failures; err != nil {
			t.Fatal(err)
		}
	}
	started := budgetTestTurn(t, turns)
	blocked := one
	if blocked.RequestID == started.RequestID {
		blocked = two
	}
	approval := budgetTestApproval(t, s, blocked.RequestID)
	for _, report := range s.ListWorkers(input.WorkerOwner.OwnerID, false).RunCostReports {
		if report.Budget == nil || report.Budget.ReservedNanoAIU != 10 || report.Budget.SpentNanoAIU != nil ||
			report.Budget.RemainingNanoAIU == nil || *report.Budget.RemainingNanoAIU != 0 {
			t.Fatalf("in-flight budget = %+v", report.Budget)
		}
	}
	if read := budgetTestApproval(t, s, blocked.RequestID); read.ID != approval.ID {
		t.Fatalf("inspection changed the decision: %+v", read)
	}
	select {
	case req := <-turns:
		t.Fatalf("the second runtime started without a decision: %s", req.RequestID)
	default:
	}
	close(release)
	if r := budgetTestWait(t, s, started.RequestID); r.Status != completed {
		t.Fatalf("first request = %+v", r)
	}
	if err := s.DecideApproval(approval.ID, DecisionAllow); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("stale budget approval = %v", err)
	}
	if r := budgetTestWait(t, s, blocked.RequestID); r.Status != failed {
		t.Fatalf("stale approval request = %+v", r)
	}

	input.SubmissionID = "after-inspection"
	receipt, err := s.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	approval = budgetTestApproval(t, s, receipt.RequestID)
	if err := s.DecideApproval(approval.ID, DecisionAllow); err != nil {
		t.Fatal(err)
	}
	if err := s.DecideApproval(approval.ID, DecisionAllow); err == nil {
		t.Fatal("a second decision reused the same approval")
	}
	if turn := budgetTestTurn(t, turns); turn.RequestID != receipt.RequestID {
		t.Fatalf("wrong request started after approval: %s", turn.RequestID)
	}
	if r := budgetTestWait(t, s, receipt.RequestID); r.Status != completed {
		t.Fatalf("approved request = %+v", r)
	}
	for _, report := range s.ListWorkers(input.WorkerOwner.OwnerID, false).RunCostReports {
		if report.Budget.SpentNanoAIU == nil || *report.Budget.SpentNanoAIU != 16 || report.Budget.ReservedNanoAIU != 0 ||
			report.Budget.RemainingNanoAIU == nil || *report.Budget.RemainingNanoAIU != 0 {
			t.Fatalf("budget after overshoot = %+v", report.Budget)
		}
	}
}

func TestRunBudgetReconcilesLateCreditsAndKeepsOwnerScopes(t *testing.T) {
	turns := make(chan worker.Request, 4)
	backend := &costBackend{script: func(_ int, req worker.Request) (string, error) {
		turns <- req
		return "done", nil
	}}
	s := budgetTestService(t, t.TempDir(), backend)
	input := budgetTestInput(t)
	first, err := s.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	turn := budgetTestTurn(t, turns)
	budgetTestWait(t, s, first.RequestID)
	check := func(spent *int64, unknown int) {
		t.Helper()
		list := s.ListWorkers(input.WorkerOwner.OwnerID, false)
		if len(list.RunCostReports) != 1 {
			t.Fatalf("owner's run reports = %+v", list.RunCostReports)
		}
		report := list.RunCostReports[list.Workers[0].RunCostGroup]
		budget := report.Budget
		if budget == nil || budget.UnknownStarts != unknown ||
			(spent == nil) != (budget.SpentNanoAIU == nil) ||
			spent != nil && *budget.SpentNanoAIU != *spent {
			t.Fatalf("budget = %+v", budget)
		}
	}
	check(nil, 1)
	if err := syntheticBudgetCredit(turn, 3); err != nil {
		t.Fatal(err)
	}
	three, seven := int64(3), int64(7)
	check(&three, 0)
	if err := turn.RecordCopilotCredits("fake-session", worker.SessionCredits{}, worker.RequestUsage{
		Credits: &worker.Credits{Measured: true, State: worker.CreditsExact, NanoAIU: &seven},
	}); err != nil {
		t.Fatal(err)
	}
	check(&seven, 0)

	other := input
	other.SubmissionID, other.WorkerOwner.OwnerID = "other", "owner-b"
	otherReceipt, err := s.Start(other)
	if err != nil {
		t.Fatal(err)
	}
	if req := budgetTestTurn(t, turns); req.RequestID != otherReceipt.RequestID {
		t.Fatalf("the independent owner did not get its own reservation: %s", req.RequestID)
	}
	budgetTestWait(t, s, otherReceipt.RequestID)
	check(&seven, 0)
	if _, err := s.Submit(SubmitInput{WorkerID: first.WorkerID, Task: "Take over", WorkerOwner: other.WorkerOwner, SubmissionID: "cross-owner"}, Coordinator); err == nil {
		t.Fatal("another owner could start spending from the first owner's budget")
	}
}

func TestRunBudgetCrashBeforeRuntimeKeepsReservationAndReplaysReceipt(t *testing.T) {
	stateDir := t.TempDir()
	input := budgetTestInput(t)
	// Persist the production transitions through reservation, then restore
	// without opening the runtime or writing a terminal outcome.
	before := newService(t.Context(), stateDir, "", "")
	w := Worker{ID: "worker_budget_crash", Runtime: RuntimeCopilot, Role: readOnly, Repository: input.Repository,
		WorkerIdentity: WorkerIdentity{RunLabel: input.RunLabel}, WorkerOwner: input.WorkerOwner,
		RunBudget: input.RunBudget, StartupPending: true, Status: queued}
	run := &workerRun{worker: w}
	key, _, err := before.prepareStart(askedStart(input.Options()), input, input.Repository)
	if err != nil {
		t.Fatal(err)
	}
	request := before.newRequest(w, input.Task, Coordinator, key, ReviewerOptions{})
	defer request.cancel()
	if err := before.checkBudgetMembershipLocked(w); err != nil {
		t.Fatal(err)
	}
	if err := before.admitWorker(run, request); err != nil {
		t.Fatal(err)
	}
	if err := before.reserveRunStart(run, request); err != nil {
		t.Fatal(err)
	}
	backend := &costBackend{script: func(_ int, _ worker.Request) (string, error) {
		return "", errors.New("the fake should never reach the provider")
	}}
	s := budgetTestService(t, stateDir, backend)
	replayed, err := s.Start(input)
	if err != nil || replayed.RequestID != request.request.RequestID {
		t.Fatalf("replayed receipt = %+v, %v", replayed, err)
	}
	for _, report := range s.ListWorkers(input.WorkerOwner.OwnerID, false).RunCostReports {
		if report.Budget == nil || report.Budget.ReservedNanoAIU != 10 || report.Budget.RemainingNanoAIU != nil || report.Budget.UnknownStarts != 1 {
			t.Fatalf("budget after interrupted start = %+v", report.Budget)
		}
	}
	input.SubmissionID = "after-crash"
	next, err := s.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	approval := budgetTestApproval(t, s, next.RequestID)
	if err := s.DecideApproval(approval.ID, DecisionDeny); err != nil {
		t.Fatal(err)
	}
	if r := budgetTestWait(t, s, next.RequestID); r.Status != failed || !strings.Contains(r.Error, "denied") {
		t.Fatalf("denied follow-up = %+v", r)
	}
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if backend.prompts != 0 {
		t.Fatalf("starts after crash and without approval = %d", backend.prompts)
	}
}

func TestUnreadableRunBudgetLedgerRefusesBeforeRuntime(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, budgetStartsFile), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	s := budgetTestService(t, dir, &costBackend{})
	if _, err := s.Start(budgetTestInput(t)); err == nil || !strings.Contains(err.Error(), "ledger is unreadable") {
		t.Fatalf("start with corrupt ledger = %v", err)
	}
	if len(s.List().Workers) != 0 {
		t.Fatal("an unreadable ledger allowed worker admission")
	}
}

func TestRunBudgetLostFirstCheckpointBlocksTheNextStart(t *testing.T) {
	s := newService(t.Context(), t.TempDir(), "", "")
	b := RunBudget{RunID: "r", LimitNanoAIU: 500, ReserveNanoAIU: 10}
	entry := budgetStart{Owner: "a", WorkerID: "worker_fixture", Runtime: RuntimeCopilot, Budget: b}
	s.budgetStarts = map[string]budgetStart{"request_fixture": entry}
	r := &requestRun{request: Request{Receipt: Receipt{RequestID: "request_fixture", WorkerID: entry.WorkerID}, Status: working}, budgetReserved: true}
	s.requests["request_fixture"] = r
	if p := s.budgetPositionLocked("a", b); p.status.RemainingNanoAIU == nil || *p.status.RemainingNanoAIU != 490 {
		t.Fatal("expected a live reservation")
	}
	s.budgetMeterFailedLocked(r)
	if p := s.budgetPositionLocked("a", b); p.status.UnknownStarts != 1 || p.status.RemainingNanoAIU != nil {
		t.Fatalf("missing first counter allowed a new start: %+v", p.status)
	}
}
