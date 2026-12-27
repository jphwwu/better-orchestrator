package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestIndependentReviewReplaysAcrossReadersAndRestart(t *testing.T) {
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	writer, reviewer := reviewRuntime(), reviewRuntime()
	s.backends.Register(worker.Codex, writer)
	s.backends.Register(worker.OpenCode, reviewer)
	original, err := s.Start(StartInput{Repository: initStartupTestRepository(t), Role: writing, Task: "Write a change", WorkerOwner: WorkerOwner{OwnerID: "owner"}, RunLabel: "Demo"})
	if err != nil {
		t.Fatal(err)
	}
	write := budgetTestTurn(t, writer.started)
	if err := os.WriteFile(filepath.Join(write.Checkout, "change"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	writer.reply <- "done"
	budgetTestWait(t, s, original.RequestID)
	input := ReviewRequestInput{RequestID: original.RequestID, WorkerOwner: WorkerOwner{OwnerID: "owner"}, Reviewer: ReviewerOptions{Runtime: RuntimeOpenCode}}
	if err := json.Unmarshal([]byte(`{"submission_id":"check"}`), &input); err != nil {
		t.Fatal(err)
	}
	first, err := s.StartIndependentReview(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	callAgain := func(service *Service) {
		t.Helper()
		replay, err := service.StartIndependentReview(t.Context(), input)
		if err != nil || replay.RequestID != first.RequestID || replay.WorkerID != first.WorkerID || replay.Reviewer == nil {
			t.Fatalf("replayed review = %+v, %v, want %s", replay, err, first.RequestID)
		}
	}
	budgetTestTurn(t, reviewer.started)
	callAgain(s)
	reviewer.reply <- coveredClean
	budgetTestWait(t, s, first.RequestID)
	callAgain(s)
	changed := input
	changed.Reviewer.Runtime = RuntimeCodex
	if _, err := s.StartIndependentReview(t.Context(), changed); err == nil {
		t.Fatal("submission reused for a different scope")
	}
	if err := json.Unmarshal([]byte(`{"submission_id":"new"}`), &input); err != nil {
		t.Fatal(err)
	}
	second, err := s.StartIndependentReview(t.Context(), input)
	if err != nil || second.RequestID == first.RequestID {
		t.Fatalf("new review = %+v, %v", second, err)
	}
	budgetTestTurn(t, reviewer.started)
	reviewer.reply <- coveredClean
	budgetTestWait(t, s, second.RequestID)
	if err := json.Unmarshal([]byte(`{"submission_id":"check"}`), &input); err != nil {
		t.Fatal(err)
	}
	restored := restartService(t, s.stateDir)
	callAgain(restored)
	if got := restored.Snapshot().RunCosts["Demo"]; got.Parts != 3 {
		t.Fatalf("want writer and two reviews, got %+v", got)
	}
}

func TestBudgetedReviewRequiresOwnerReplayAndAnExplicitDecision(t *testing.T) {
	turns := make(chan worker.Request, 2)
	s := budgetTestService(t, t.TempDir(), &costBackend{script: func(i int, req worker.Request) (string, error) {
		turns <- req
		if i == 1 {
			if err := os.WriteFile(filepath.Join(req.Checkout, "change"), []byte("new"), 0600); err != nil {
				return "", err
			}
			return "done", syntheticBudgetCredit(req, 7)
		}
		return fixtureReview(req.Checkout, actionableVerdict), syntheticBudgetCredit(req, 12)
	}})
	start := budgetTestInput(t)
	start.Role = writing
	w, err := s.Start(start)
	if err != nil {
		t.Fatal(err)
	}
	if r := budgetTestWait(t, s, w.RequestID); r.Status != completed {
		t.Fatalf("writer: %s", r.Error)
	}
	budgetTestTurn(t, turns)
	before := s.List()
	writer := before.Workers[0]
	position := before.RunCostReports[writer.RunCostGroup].Budget
	if writer.NextPaidStep != "review" || writer.RunBudget == nil || writer.RunBudget.ReserveNanoAIU != 10 || position == nil || position.RemainingNanoAIU == nil || *position.RemainingNanoAIU != 3 || position.ReservedNanoAIU != 0 {
		t.Fatalf("before optional review: %+v %+v", writer, position)
	}
	input := ReviewRequestInput{RequestID: w.RequestID, WorkerOwner: start.WorkerOwner, Reviewer: ReviewerOptions{Runtime: RuntimeCopilot}}
	if _, err = s.StartIndependentReview(t.Context(), input); err == nil {
		t.Fatal("legacy client started a budgeted review")
	}
	input.SubmissionID = "budget-review"
	foreign := input
	foreign.WorkerOwner.OwnerID = "other"
	if _, err = s.StartIndependentReview(t.Context(), foreign); err == nil {
		t.Fatal("foreign owner started a budgeted review")
	}
	r, err := s.StartIndependentReview(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	approval := budgetTestApproval(t, s, r.RequestID)
	if !strings.Contains(approval.Purpose, "review") || !strings.Contains(approval.Purpose, "3 nano-AIU available") || !strings.Contains(approval.Rights, "0 reserved") {
		t.Fatalf("missing terms: %+v", approval)
	}
	if replay, err := s.StartIndependentReview(t.Context(), input); err != nil || replay.RequestID != r.RequestID {
		t.Fatalf("pending replay %+v %v", replay, err)
	}
	if len(turns) != 0 || budgetTestApproval(t, s, r.RequestID).ID != approval.ID {
		t.Fatal("replay answered the approval")
	}
	if err = s.DecideApproval(approval.ID, DecisionAllow); err != nil {
		t.Fatal(err)
	}
	if got := budgetTestTurn(t, turns); got.RequestID != r.RequestID {
		t.Fatal("wrong review started")
	}
	budgetTestWait(t, s, r.RequestID)
	after := s.List()
	if got := after.Workers[0].NextPaidStep; got != "correction" {
		t.Fatalf("after findings, next step = %s", got)
	}
	for _, report := range after.RunCostReports {
		if report.Budget == nil || report.Budget.SpentNanoAIU == nil || *report.Budget.SpentNanoAIU != 19 {
			t.Fatalf("budget = %+v", report.Budget)
		}
	}
}

func TestProjectOnlyNeverOffersOrStartsAStandaloneReview(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("project access requires macOS")
	}
	setFakeCopilot(t, filepath.Join(t.TempDir(), "fake.log"))
	turns := make(chan worker.Request, 2)
	s := budgetTestService(t, t.TempDir(), &costBackend{script: func(i int, req worker.Request) (string, error) {
		turns <- req
		if i == 1 {
			return "done", os.WriteFile(filepath.Join(req.Checkout, "change"), []byte("new"), 0600)
		}
		return `{"verdict":"clean"}`, nil
	}})
	start := budgetTestInput(t)
	start.RunBudget = nil
	start.Role = writing
	start.ProjectOnly = true
	w, err := s.Start(start)
	if err != nil {
		t.Fatal(err)
	}
	if r := budgetTestWait(t, s, w.RequestID); r.Status != completed {
		t.Fatalf("writer: %s", r.Error)
	}
	budgetTestTurn(t, turns)
	if step := s.List().Workers[0].NextPaidStep; step != "" {
		t.Errorf("restricted writer offered %s", step)
	}
	input := ReviewRequestInput{RequestID: w.RequestID, WorkerOwner: start.WorkerOwner, Reviewer: ReviewerOptions{Runtime: RuntimeCopilot}, SubmissionID: "unsafe"}
	if _, err := s.Submit(SubmitInput{WorkerID: w.WorkerID, Task: "add a review", Reviewer: input.Reviewer}, Coordinator); err == nil || !strings.Contains(err.Error(), "project_only") {
		t.Errorf("unbudgeted follow-up with reviewer: %v", err)
	}
	if _, err := s.StartIndependentReview(t.Context(), input); err == nil || !strings.Contains(err.Error(), "project_only") {
		t.Fatalf("unbudgeted project-only review: %v", err)
	}
	input.Profile = "missing"
	if _, err := s.StartIndependentReview(t.Context(), input); err == nil || !strings.Contains(err.Error(), "project_only") {
		t.Fatalf("review resolved profile before checking access: %v", err)
	}
	if len(turns) != 0 || len(s.List().Workers) != 1 {
		t.Fatal("unexpected reviewer launch")
	}
}
