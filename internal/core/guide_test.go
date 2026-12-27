package core

import (
	"context"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestGuidePinsAdmissionAndRequiresBudgetDecision(t *testing.T) {
	turns := make(chan worker.Request, 4)
	s := budgetTestService(t, t.TempDir(), &costBackend{script: func(_ int, r worker.Request) (string, error) { turns <- r; return "unexpected", nil }})
	input := budgetTestInput(t)
	owner := input.WorkerOwner
	plan := GuidePlan{Run: "counter", Repository: input.Repository, Budget: input.RunBudget, Tasks: []GuideTask{
		{Name: "first", Task: "One", Runtime: RuntimeCodex}, {Name: "second", Task: "Two", Runtime: RuntimeCodex},
	}}
	preview, err := s.Guide(t.Context(), owner, GuideInput{Plan: plan})
	if err != nil || preview.Confirm == "" {
		t.Fatalf("preview: %+v %v", preview, err)
	}
	if _, err := gitOutput(t.Context(), plan.Repository, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "Moved", "--allow-empty"); err != nil {
		t.Fatal(err)
	}
	start := GuideInput{Plan: plan, Confirm: preview.Confirm}
	if _, err := s.Guide(t.Context(), owner, start); err == nil || len(s.ListWorkers(owner.OwnerID, false).Workers) != 0 {
		t.Fatal("accepted changed HEAD")
	}
	preview, err = s.Guide(t.Context(), owner, GuideInput{Plan: plan})
	if err != nil {
		t.Fatal(err)
	}
	start.Confirm = preview.Confirm
	if _, err := s.Guide(t.Context(), WorkerOwner{OwnerID: "other"}, start); err == nil {
		t.Fatal("used another conversation's preview")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Guide(ctx, owner, start); err == nil || len(s.ListWorkers(owner.OwnerID, false).Workers) != 0 {
		t.Fatal("started after cancellation")
	}
	report, err := s.Guide(t.Context(), owner, start)
	if err != nil || len(report.Current) != 2 {
		t.Fatalf("start: %+v %v", report, err)
	}
	for _, r := range report.Current {
		approval := budgetTestApproval(t, s, r.RequestID)
		if err := s.DecideApproval(approval.ID, DecisionDeny); err != nil {
			t.Fatal(err)
		}
		if result := budgetTestWait(t, s, r.RequestID); result.Status != failed || !strings.Contains(result.Error, "denied") {
			t.Fatalf("budget denial: %+v", result)
		}
	}
	replay, err := s.Guide(t.Context(), owner, start)
	if err != nil || replay.Costs == nil || replay.Costs.Budget == nil || replay.Costs.Budget.LimitNanoAIU != 10 || len(turns) != 0 {
		t.Fatalf("unsafe replay: %+v %v", replay, err)
	}
	for i, r := range replay.Current {
		if r.RequestID != report.Current[i].RequestID {
			t.Fatal("duplicate start")
		}
	}
	plan.Tasks[1].AskApprovals = true
	if _, err := s.Guide(t.Context(), owner, GuideInput{Plan: plan}); err == nil {
		t.Fatal("changed rights accepted on resume")
	}
}

func TestGuideBindsFollowUpToOriginalOwner(t *testing.T) {
	s := budgetTestService(t, t.TempDir(), &costBackend{script: func(_ int, r worker.Request) (string, error) { return "ready", nil }})
	owner, other := WorkerOwner{OwnerID: "first"}, WorkerOwner{OwnerID: "second"}
	plan := GuidePlan{Run: "one", Repository: initStartupTestRepository(t), Tasks: []GuideTask{
		{Name: "net", Task: "One", Runtime: RuntimeCodex}, {Name: "nets", Task: "Two", Runtime: RuntimeCodex},
	}}
	start := func(owner WorkerOwner) GuideReport {
		preview, err := s.Guide(t.Context(), owner, GuideInput{Plan: plan})
		if err != nil {
			t.Fatal(err)
		}
		report, err := s.Guide(t.Context(), owner, GuideInput{Plan: plan, Confirm: preview.Confirm})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range report.Current {
			if result := budgetTestWait(t, s, r.RequestID); result.Status != completed {
				t.Fatalf("writer: %v", result.Error)
			}
		}
		return report
	}
	a, b := start(owner), start(other)
	if a.Current[0].WorkerID == b.Current[0].WorkerID {
		t.Fatal("namesakes shared a worker")
	}
	request := GuideInput{Plan: plan, Follow: &GuideFollow{RequestID: a.Current[0].RequestID, Task: "Amend"}}
	if _, err := s.Guide(t.Context(), other, request); err == nil {
		t.Fatal("foreign follow-up")
	}
	update, err := s.Guide(t.Context(), owner, request)
	if err != nil {
		t.Fatal(err)
	}
	next := update.Current[0]
	if next.WorkerID != a.Current[0].WorkerID || next.RequestID == request.Follow.RequestID {
		t.Fatal("misrouted follow-up")
	}
	budgetTestWait(t, s, next.RequestID)
	if _, err := s.Submit(SubmitInput{WorkerOwner: other, WorkerID: next.WorkerID, Task: "Take over"}, Coordinator); err != nil {
		t.Fatal(err)
	}
	request.Follow.RequestID = next.RequestID
	if _, err := s.Guide(t.Context(), owner, request); err == nil {
		t.Fatal("former owner could send")
	}
	if _, err := s.Guide(t.Context(), owner, GuideInput{Plan: plan}); err == nil {
		t.Fatal("former owner acquired run on resume")
	}
}

func TestGuideBlocksProjectOnlyReviewSourceBeforeFirstStart(t *testing.T) {
	setFakeCopilot(t, t.TempDir()+"/fake.log")
	s, _, _ := openStartOptionsService(t, t.TempDir(), false)
	s.backends.Register(worker.Runtime(RuntimeCopilot), s.backends.Registered(worker.Codex))
	owner := WorkerOwner{OwnerID: "owner"}
	plan := GuidePlan{Run: "preflight", Repository: initStartupTestRepository(t), Tasks: []GuideTask{
		{Name: "first", Task: "One", Runtime: RuntimeCodex},
		{Name: "second", Task: "Two", Runtime: RuntimeCodex},
		{Name: "third", Task: "Three\nReview source: terms.md", Runtime: RuntimeCopilot, ProjectOnly: true},
	}}
	for _, confirm := range []string{"", "stale"} {
		report, err := s.Guide(t.Context(), owner, GuideInput{Plan: plan, Confirm: confirm})
		if err == nil || !strings.Contains(err.Error(), "third") || !strings.Contains(err.Error(), "project_only") || !strings.Contains(err.Error(), "review") || report.Confirm != "" || len(s.List().Workers) != 0 {
			t.Errorf("incompatible plan did not identify required review: confirm=%q err=%v", report.Confirm, err)
		}
	}
}
