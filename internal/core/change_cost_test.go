package core

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// A writer, two reviews and a correction use the same provider unit. The
// last reviewer sends a replacement checkpoint after returning its verdict.
func TestRunCostBreakdownReconcilesLateReviewAndCorrection(t *testing.T) {
	turns := make(chan worker.Request, 8)
	dir := t.TempDir()
	s := budgetTestService(t, dir, &costBackend{script: func(i int, req worker.Request) (string, error) {
		turns <- req
		switch i {
		case 1, 3:
			if err := os.WriteFile(filepath.Join(req.Checkout, "answer"), []byte(map[int]string{1: "41", 3: "42"}[i]), 0600); err != nil {
				return "", err
			}
			return "done", syntheticBudgetCredit(req, int64(i))
		case 2, 5:
			return fixtureReview(req.Checkout, actionableVerdict), syntheticBudgetCredit(req, 20)
		case 6:
			_, data, _ := strings.Cut(req.Task, "\nFindings:\n")
			var findings []struct{ ID string }
			if json.Unmarshal([]byte(data), &findings) != nil || len(findings) != 1 {
				return "", errors.New("expected one finding")
			}
			return singleDecision(findings[0].ID, "refuted"), syntheticBudgetCredit(req, 5)
		case 4, 7:
			return fixtureReview(req.Checkout, coveredClean), syntheticBudgetCredit(req, 4)
		default:
			return `{"verdict":"clean"}`, syntheticBudgetCredit(req, 4)
		}
	}})
	start := budgetTestInput(t)
	start.Role = writing
	start.RunBudget.LimitNanoAIU = 100
	start.Reviewer = ReviewerOptions{Runtime: RuntimeCopilot, CorrectionRounds: 1}
	receipt, err := s.Start(start)
	if err != nil {
		t.Fatal(err)
	}
	var last worker.Request
	var corrected string
	for i := 1; i <= 4; i++ {
		last = budgetTestTurn(t, turns)
		if i == 3 {
			corrected = last.RequestID
		}
		if r := budgetTestWait(t, s, last.RequestID); r.Status != completed {
			t.Fatalf("step %d failed: %s", i, r.Error)
		}
	}
	late := int64(11)
	if err := last.RecordCopilotCredits("fake-session", worker.SessionCredits{}, worker.RequestUsage{Credits: &worker.Credits{Measured: true, State: worker.CreditsExact, NanoAIU: &late}}); err != nil {
		t.Fatal(err)
	}
	// Inspect the original loop, then order two additional reviews of the
	// corrected revision. The first includes a verifier. Its replay is free.
	initial := s.List()
	original := initial.RunCostReports[initial.Workers[0].RunCostGroup]
	assertExactCredits(t, original.Full, 35)
	assertExactCredits(t, original.ByStep["review"], 31)
	verify := true
	input := ReviewRequestInput{WorkerOwner: start.WorkerOwner, RequestID: corrected, SubmissionID: "review1", Reviewer: ReviewerOptions{Runtime: RuntimeCopilot, VerifyFindings: &verify}}
	panel, err := s.StartIndependentReview(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	for i := 5; i <= 6; i++ {
		turn := budgetTestTurn(t, turns)
		result := budgetTestWait(t, s, turn.RequestID)
		if i == 6 && (result.Review == nil || result.Review.Status != cleanAfterVerification) {
			t.Fatalf("verification: %+v", result)
		}
	}
	if replay, err := s.StartIndependentReview(t.Context(), input); err != nil || replay.RequestID != panel.RequestID {
		t.Fatalf("replay %+v: %v", replay, err)
	}
	fresh := input
	fresh.SubmissionID = "review2"
	second, err := s.StartIndependentReview(t.Context(), fresh)
	if err != nil || second.RequestID == panel.RequestID {
		t.Fatalf("second review %+v: %v", second, err)
	}
	budgetTestWait(t, s, second.RequestID)
	start.SubmissionID = "discarded"
	start.Reviewer = ReviewerOptions{}
	discard, err := s.Start(start)
	if err != nil {
		t.Fatal(err)
	}
	budgetTestWait(t, s, discard.RequestID)
	start.Role, start.Kind, start.SubmissionID = readOnly, "reviewer", "shared"
	shared, err := s.Start(start)
	if err != nil {
		t.Fatal(err)
	}
	budgetTestWait(t, s, shared.RequestID)
	restored := budgetTestService(t, dir, &costBackend{})
	for _, service := range []*Service{s, restored} {
		list, err := service.ListWorkerCosts(start.WorkerOwner.OwnerID, false, []string{corrected + "," + discard.RequestID})
		if err != nil {
			t.Fatal(err)
		}
		if replay, err := service.StartIndependentReview(t.Context(), input); err != nil || replay.RequestID != panel.RequestID {
			t.Fatalf("late replay %+v: %v", replay, err)
		}
		if len(list.RunCostReports) != 1 {
			t.Fatalf("reports: %+v", list)
		}
		report := list.RunCostReports[list.Workers[0].RunCostGroup]
		if report.LargestCreditStep != "review" || report.Full.Parts != 9 || report.Budget == nil || report.Budget.SpentNanoAIU == nil || *report.Budget.SpentNanoAIU != 72 || report.Unassigned == nil {
			t.Fatalf("want 72 nano-AIU, largest review for %s: %+v", receipt.RequestID, report)
		}
		assertExactCredits(t, report.Full, 72)
		assertExactCredits(t, report.AdoptedChanges[corrected], 68)
		assertExactCredits(t, *report.Unassigned, 4)
		for step, want := range map[string]int64{"writing": 5, "review": 59, "correction": 3, "verification": 5} {
			assertExactCredits(t, report.ByStep[step], want)
		}
	}
}

func assertExactCredits(t *testing.T, sum CostSum, want int64) {
	t.Helper()
	for _, u := range sum.Units {
		if u.Kind == "credits" && u.Credits != nil && u.Credits.State == worker.CreditsExact && u.Credits.NanoAIU != nil && *u.Credits.NanoAIU == want {
			return
		}
	}
	t.Fatalf("want %d nano-AIU, got %+v", want, sum)
}

func TestChangeCostsPartitionExplicitAttemptsSharedWorkAndAborts(t *testing.T) {
	turns := make(chan worker.Request, 6)
	s := budgetTestService(t, t.TempDir(), &costBackend{script: func(i int, req worker.Request) (string, error) {
		if err := syntheticBudgetCredit(req, int64(i)); err != nil {
			return "", err
		}
		turns <- req
		if i == 4 {
			select {
			case <-req.Cancel.Done():
				return "", req.Cancel.Err()
			case <-req.Service.Done():
				return "", req.Service.Err()
			}
		}
		return "done", nil
	}})
	start := budgetTestInput(t)
	start.RunBudget = nil
	run := func(id, role, kind string) string {
		t.Helper()
		start.SubmissionID, start.Role, start.Kind = id, role, kind
		receipt, err := s.Start(start)
		if err != nil {
			t.Fatal(err)
		}
		budgetTestTurn(t, turns)
		if id == "abort" {
			if _, err := s.Cancel(receipt.WorkerID, CancelOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		budgetTestWait(t, s, receipt.RequestID)
		return receipt.RequestID
	}
	discard := run("discard", writing, "")
	adopted := run("take", writing, "")
	shared := run("shared", readOnly, "reviewer")
	abort := run("abort", readOnly, "")
	list, err := s.ListWorkerCosts(start.WorkerOwner.OwnerID, false, []string{adopted + "," + discard})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.RunCostReports) != 1 {
		t.Fatalf("expected one report: %+v", list)
	}
	for _, report := range list.RunCostReports {
		assertExactCredits(t, report.Full, 10)
		assertExactCredits(t, report.ByStep["review"], 3)
		if report.Unassigned == nil || report.Aborted == nil || len(report.AdoptedChanges) != 1 {
			t.Fatalf("wrong partition: %+v", report)
		}
		assertExactCredits(t, report.AdoptedChanges[adopted], 3)
		assertExactCredits(t, *report.Unassigned, 3)
		assertExactCredits(t, *report.Aborted, 4)
	}
	for _, args := range [][]string{{adopted, adopted}, {adopted + "," + shared, discard + "," + shared}, {abort}, {"missing"}} {
		if _, err := s.ListWorkerCosts(start.WorkerOwner.OwnerID, false, args); err == nil {
			t.Fatalf("accepted overlapping or invalid assignment %v", args)
		}
	}
}

func TestOldCopilotTokenRecordDoesNotMakeTheRunPriceExact(t *testing.T) {
	s := budgetTestService(t, t.TempDir(), &costBackend{script: func(i int, req worker.Request) (string, error) {
		if i == 1 {
			reportFinal(req, 7, 3)
			return "only tokens", nil
		}
		return "done", syntheticBudgetCredit(req, 12)
	}})
	start := budgetTestInput(t)
	start.RunBudget = nil
	for _, id := range []string{"older", "newer"} {
		start.SubmissionID = id
		r, err := s.Start(start)
		if err != nil {
			t.Fatal(err)
		}
		budgetTestWait(t, s, r.RequestID)
	}
	list, err := s.ListWorkerCosts(start.WorkerOwner.OwnerID, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	report := list.RunCostReports[list.Workers[0].RunCostGroup]
	if report.LargestCreditStep != "" || !report.Full.Incomplete || report.Full.Partial != 1 || report.Full.Measured != 1 || report.Unassigned == nil || !report.Unassigned.Incomplete {
		t.Fatalf("missing price called complete: %+v", report)
	}
	credits := report.Full.Units[0].Credits
	if credits == nil || credits.NanoAIU == nil || *credits.NanoAIU != 12 || credits.State != worker.CreditsPartial {
		t.Fatalf("credits: %+v", credits)
	}
}

func TestLiveCounterAndInterruptedRunDoNotClaimAFinalTotal(t *testing.T) {
	dir := t.TempDir()
	turn := make(chan worker.Request, 1)
	s, stop := newCostService(t, dir, &costBackend{script: func(i int, req worker.Request) (string, error) {
		reportFinal(req, 7, 3)
		turn <- req
		<-req.Service.Done()
		return "", worker.ErrInterrupted
	}})
	receipt, err := s.Start(StartInput{Runtime: RuntimeClaudeCode, Repository: initStartupTestRepository(t), RunLabel: "Demo", Task: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	budgetTestTurn(t, turn)
	check := func(service *Service, interrupted bool) {
		t.Helper()
		list, err := service.ListWorkerCosts("", true, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, report := range list.RunCostReports {
			if !report.Full.Incomplete || report.Full.Parts != 1 || report.Full.Partial != 1 || len(report.Full.Units) != 1 || report.Full.Units[0].Tokens.InputTokens != 7 || interrupted != (report.Aborted != nil) {
				t.Errorf("wrong status for %s (interrupted=%v): %+v", receipt.RequestID, interrupted, report)
			}
		}
		if len(list.RunCostReports) != 1 {
			t.Fatalf("missing report: %+v", list)
		}
	}
	check(s, false)
	stop()
	check(restartService(t, dir), true)
}
