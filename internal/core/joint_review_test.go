package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestJointReviewRequiresFreshCombinedEvidenceAfterCorrection(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	commitTestFile(t, repo, "rate", "echo express", "Initial service name")
	commitTestFile(t, repo, "total", "echo $(($1 + 250))", "Include surcharge")
	commitTestFile(t, repo, codingStandards, "Use integer cents.", "Standards")
	start := StartInput{Repository: repo, Role: writing, Task: "Compute fees", RunLabel: "fees",
		WorkerOwner: WorkerOwner{OwnerID: "owner"}, Reviewer: reviewerWith(0),
		CheckCommands: []string{"test -s total && test -s rate"}, RequiredCases: []RequiredCase{{"v2", "sh total", "9000", "9250"}}}
	f := startCheckFixture(t, t.TempDir(), start, nil, func(s *Service) { s.checkRunner = runJointFixtureCommand })
	first := f.receipt
	second, err := f.Start(start)
	if err != nil {
		t.Fatal(err)
	}
	secondPath := f.turn(f.writer).Checkout
	complete := func(writer Receipt) {
		t.Helper()
		f.writer.reply <- "Done"
		request := f.wait(writer.RequestID)
		if request.Check == nil || request.Check.Status != checkPassed || request.Review == nil {
			t.Fatalf("individual check: %+v", request)
		}
		f.turn(f.reviewer)
		f.reviewer.reply <- coveredClean
		f.wait(request.Review.ReviewerRequestID)
	}
	commitTestFile(t, f.checkout, "rate", "echo express-next-day", "Rename express")
	complete(first)
	commitTestFile(t, secondPath, "total", `fee=0
if [ "$(sh rate)" = express ]; then fee=250; fi
echo $(($1 + fee))`, "Look up fee")
	complete(second)
	s := f.Service
	input := JointCheckInput{Repository: repo, Run: runJointFixtureCommand, Inspect: func(ctx context.Context) ([]RequestChanges, error) {
		return []RequestChanges{inspectChanges(t, s, first.RequestID, false), inspectChanges(t, s, second.RequestID, false)}, nil
	}}
	owner := "owner"
	options := JointReviewOptions{SubmissionID: "combined", Reviewer: ReviewerSpec{Runtime: RuntimeOpenCode}}
	broken, err := s.CheckJointReview(t.Context(), input, owner, options)
	if err == nil || broken.ReadyForDecision || broken.CombinedReview != nil || !strings.Contains(broken.Blocker, `expected "9250", got "9000"`) {
		t.Fatalf("interaction missed: %+v %v", broken, err)
	}
	f.noTurn(f.reviewer)
	second, err = f.Submit(SubmitInput{WorkerID: second.WorkerID, Task: "Charge both express names", Reviewer: reviewerWith(0)}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	f.turn(f.writer)
	commitTestFile(t, secondPath, "total", `case "$(sh rate)" in express|express-next-day) echo $(($1 + 250));; *) echo "$1";; esac`, "Cover both names")
	complete(second)
	pending, err := s.CheckJointReview(t.Context(), input, owner, options)
	if err != nil || pending.Tree == broken.Tree || !pending.ChecksPassed || pending.ReadyForDecision || pending.CombinedReview == nil || pending.CombinedReview.Status != "pending" {
		t.Fatalf("waiting for independent review: %+v %v", pending, err)
	}
	turn := f.turn(f.reviewer)
	for file, want := range map[string][]string{
		"committed.patch":  {"diff --git a/rate", "diff --git a/total"},
		"requirements.txt": {"Implement the answer", "Compute fees", "Charge both express names"},
		"checks.txt":       {`expected "9250" actual "9250"`},
		"standards.txt":    {"Use integer cents."},
	} {
		data, err := os.ReadFile(filepath.Join(turn.Checkout, file))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range want {
			if !strings.Contains(string(data), line) {
				t.Fatalf("%s lacks %q: %s", file, line, data)
			}
		}
	}
	f.reviewer.reply <- coveredClean
	f.wait(turn.RequestID)
	options.Reviewer = ReviewerSpec{}
	f.stop()
	f.WaitForShutdown()
	s = restartService(t, f.stateDir)
	done, err := s.CheckJointReview(t.Context(), input, owner, options)
	if err != nil || !done.ChecksPassed || !done.ReadyForDecision || done.Tree != pending.Tree || done.CombinedReview == nil || done.CombinedReview.Status != "clean" || done.CombinedReview.ReviewerRequestID != turn.RequestID || !strings.Contains(done.NextAction, "manual") {
		t.Fatalf("fresh review not recognized: %+v %v", done, err)
	}
	if got := s.Snapshot().RunCosts["fees"]; got.Parts != 7 {
		t.Fatalf("expected three writing requests and four reviews, got %+v", got)
	}
}

func TestJointReviewBudgetApprovalAndReplay(t *testing.T) {
	t.Parallel()
	writes := make(chan worker.Request, 2)
	applied := make(chan struct{})
	turns := make(chan string, 8)
	s := budgetTestService(t, t.TempDir(), &costBackend{script: func(i int, req worker.Request) (string, error) {
		turns <- req.RequestID
		switch i {
		case 1, 3:
			writes <- req
			select {
			case <-applied:
				return "done", syntheticBudgetCredit(req, 4)
			case <-req.Service.Done():
				return "", req.Service.Err()
			}
		case 2:
			return fixtureReview(req.Checkout, coveredClean), syntheticBudgetCredit(req, 3)
		default:
			return "unreadable", syntheticBudgetCredit(req, 5)
		}
	}})
	s.checkRunner = runJointFixtureCommand
	start := budgetTestInput(t)
	start.Role = writing
	start.CheckCommands = []string{"test -s one || test -s two"}
	start.RunBudget.LimitNanoAIU = 20
	start.Reviewer = ReviewerOptions{Runtime: RuntimeCopilot}
	var ids []string
	for _, name := range []string{"one", "two"} {
		start.SubmissionID = name
		r, err := s.Start(start)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.RequestID)
		turn := budgetTestTurn(t, writes)
		commitTestFile(t, turn.Checkout, name, name, "Write "+name)
		applied <- struct{}{}
		result := budgetTestWait(t, s, r.RequestID)
		if result.Review != nil {
			budgetTestWait(t, s, result.Review.ReviewerRequestID)
		}
		start.Reviewer = ReviewerOptions{}
	}
	input := JointCheckInput{Repository: start.Repository, Run: runJointFixtureCommand, Inspect: func(ctx context.Context) ([]RequestChanges, error) {
		var changes []RequestChanges
		for _, id := range ids {
			c, err := s.InspectRequestChanges(ctx, id, false)
			if err != nil {
				return nil, err
			}
			changes = append(changes, c)
		}
		return changes, nil
	}}
	opts := JointReviewOptions{SubmissionID: "pair", Reviewer: ReviewerSpec{Runtime: RuntimeCopilot}}
	owner := start.WorkerOwner.OwnerID
	if _, err := s.CheckJointReview(t.Context(), input, "other", opts); err == nil {
		t.Fatal("foreign owner started a review")
	}
	type response struct {
		report JointCheckReport
		err    error
	}
	results := make(chan response, 2)
	for range 2 {
		go func() {
			report, err := s.CheckJointReview(t.Context(), input, owner, opts)
			results <- response{report, err}
		}()
	}
	a, b := <-results, <-results
	if a.err != nil || b.err != nil || a.report.ReadyForDecision || b.report.ReadyForDecision || a.report.CombinedReview == nil || b.report.CombinedReview == nil || a.report.CombinedReview.ReviewerRequestID != b.report.CombinedReview.ReviewerRequestID {
		t.Fatalf("concurrent budget holds: %+v %+v", a, b)
	}
	id := a.report.CombinedReview.ReviewerRequestID
	approval := budgetTestApproval(t, s, id)
	if len(turns) != 3 || !strings.Contains(approval.Purpose, "9 nano-AIU available") {
		t.Fatalf("review bypassed approval: %d turns, %+v", len(turns), approval)
	}
	changed := opts
	changed.Reviewer.Model = "different"
	if _, err := s.CheckJointReview(t.Context(), input, owner, changed); err == nil || len(turns) != 3 || budgetTestApproval(t, s, id).ID != approval.ID {
		t.Fatal("replay changed the reviewer or budget decision")
	}
	if err := s.DecideApproval(approval.ID, DecisionAllow); err != nil {
		t.Fatal(err)
	}
	budgetTestWait(t, s, id)
	opts.Reviewer = ReviewerSpec{}
	report, err := s.CheckJointReview(t.Context(), input, owner, opts)
	if err == nil || report.ReadyForDecision || !report.ChecksPassed || !strings.Contains(report.Blocker, "Malformed reviewer verdict") || len(turns) != 4 {
		t.Fatalf("malformed answer led to retry or acceptance: %+v, %v, %d turns", report, err, len(turns))
	}
	list := s.List()
	cost := list.RunCostReports[list.Workers[0].RunCostGroup]
	assertExactCredits(t, cost.Full, 16)
	assertExactCredits(t, cost.ByStep["review"], 8)
}

func TestJointReviewRefusesDifferentRunsAndBudgets(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	start := StartInput{Repository: repo, Role: writing, Task: "Add one file", Reviewer: reviewerWith(0), RunLabel: "pair", WorkerOwner: WorkerOwner{OwnerID: "owner"}, CheckCommands: []string{"true"}}
	f := startCheckFixture(t, t.TempDir(), start, nil, func(s *Service) { s.checkRunner = runJointFixtureCommand })
	commitTestFile(t, f.checkout, "one", "one", "One")
	f.writer.reply <- "done"
	f.wait(f.receipt.RequestID)
	f.turn(f.reviewer)
	f.reviewer.reply <- coveredClean
	f.wait(inspectChanges(t, f.Service, f.receipt.RequestID, false).Review.ReviewerRequestID)
	start.Reviewer = ReviewerOptions{}
	for _, test := range []struct {
		name, label string
		budget      *RunBudget
	}{
		{"label", "different", nil},
		{"budget", "pair", &RunBudget{RunID: "new", LimitNanoAIU: 100, ReserveNanoAIU: 1}},
	} {
		t.Run(test.name, func(t *testing.T) {
			other := start
			other.SubmissionID = test.name
			other.RunLabel = test.label
			other.RunBudget = test.budget
			receipt, err := f.Start(other)
			if err != nil {
				t.Fatal(err)
			}
			if test.budget != nil {
				approval := budgetTestApproval(t, f.Service, receipt.RequestID)
				if err := f.DecideApproval(approval.ID, DecisionAllow); err != nil {
					t.Fatal(err)
				}
			}
			commitTestFile(t, f.turn(f.writer).Checkout, "two", "two", "Two")
			f.writer.reply <- "done"
			f.wait(receipt.RequestID)
			input := JointCheckInput{Repository: repo, Run: runJointFixtureCommand, Inspect: func(ctx context.Context) ([]RequestChanges, error) {
				return []RequestChanges{inspectChanges(t, f.Service, f.receipt.RequestID, false), inspectChanges(t, f.Service, receipt.RequestID, false)}, nil
			}}
			report, err := f.CheckJointReview(t.Context(), input, "owner", JointReviewOptions{SubmissionID: "joint", Reviewer: ReviewerSpec{Runtime: RuntimeOpenCode}})
			if err == nil || report.ReadyForDecision || report.CombinedReview != nil || !strings.Contains(report.Blocker, "same run, budget") {
				t.Fatalf("incompatible writer: %+v %v", report, err)
			}
			f.noTurn(f.reviewer)
		})
	}
}

func TestJointReviewInterruptedDuringVerdictDoesNotStayPending(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	start := StartInput{Repository: repo, Role: writing, Task: "Write file", WorkerOwner: WorkerOwner{OwnerID: "owner"}, Reviewer: reviewerWith(0), CheckCommands: []string{"true"}}
	f := startCheckFixture(t, t.TempDir(), start, nil)
	commitTestFile(t, f.checkout, "one", "1", "First")
	f.writer.reply <- "Done"
	first := f.wait(f.receipt.RequestID)
	f.turn(f.reviewer)
	f.reviewer.reply <- coveredClean
	f.wait(first.Review.ReviewerRequestID)
	start.Reviewer = ReviewerOptions{}
	second, err := f.Start(start)
	if err != nil {
		t.Fatal(err)
	}
	commitTestFile(t, f.turn(f.writer).Checkout, "two", "2", "Second")
	f.writer.reply <- "Done"
	f.wait(second.RequestID)
	s := f.Service
	input := JointCheckInput{Repository: repo, Run: runJointFixtureCommand, Inspect: func(ctx context.Context) ([]RequestChanges, error) {
		return []RequestChanges{inspectChanges(t, s, first.RequestID, false), inspectChanges(t, s, second.RequestID, false)}, nil
	}}
	opts := JointReviewOptions{SubmissionID: "interrupted", Reviewer: ReviewerSpec{Runtime: RuntimeOpenCode}}
	pending, err := s.CheckJointReview(t.Context(), input, "owner", opts)
	if err != nil || pending.CombinedReview == nil {
		t.Fatalf("joint: %+v %v", pending, err)
	}
	turn := f.turn(f.reviewer)
	f.stop()
	f.WaitForShutdown()
	// A crash can also leave the owned snapshot behind.
	if err := os.MkdirAll(turn.Checkout, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(turn.Checkout, ".owned-by-"+pending.CombinedReview.ReviewerWorkerID), nil, 0600); err != nil {
		t.Fatal(err)
	}
	s = restartService(t, f.stateDir)
	status, err := s.Status(turn.RequestID)
	if err != nil || status.Status != interrupted || !status.WorkerClosed || status.Review == nil || status.Review.Status != reviewIncomplete || !strings.Contains(status.Review.Reason, interrupted) {
		t.Errorf("interrupted request: %s closed=%t err=%v", status.Status, status.WorkerClosed, err)
	}
	if _, err := os.Stat(turn.Checkout); !os.IsNotExist(err) {
		t.Errorf("snapshot still present: %v", err)
	}
	opts.Reviewer = ReviewerSpec{}
	report, err := s.CheckJointReview(t.Context(), input, "owner", opts)
	if err == nil || report.ReadyForDecision || report.CombinedReview == nil || report.CombinedReview.Status != reviewIncomplete || !strings.Contains(report.Blocker, interrupted) || report.CombinedReview.ReviewerRequestID != turn.RequestID {
		t.Fatalf("replayed review: %s %s %v", report.ReviewCoverage, report.Blocker, err)
	}
}
