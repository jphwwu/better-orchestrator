package core

import (
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestRunCostReportSeparatesOwnersAndVisibleSelection(t *testing.T) {
	s := newService(t.Context(), t.TempDir(), "", "")
	a := WorkerOwner{OwnerID: "owner-a", OwnerLabel: "Alice"}
	b := WorkerOwner{OwnerID: "owner-b", OwnerLabel: "Bob"}
	label := WorkerIdentity{RunLabel: "Release"}
	writer := Worker{ID: "writer", WorkerOwner: a, WorkerIdentity: label, RequestIDs: []string{"root", "correction"}}
	reviewer := Worker{ID: "reviewer", WorkerOwner: a, WorkerIdentity: label, RequestIDs: []string{"review"}, ReviewOf: "root"}
	verifier := Worker{ID: "verifier", WorkerOwner: a, WorkerIdentity: label, RequestIDs: []string{"verification"}, ReviewOf: "root"}
	successor := Worker{ID: "successor", WorkerOwner: a, WorkerIdentity: label, RequestIDs: []string{"restarted"}}
	other := Worker{ID: "other", WorkerOwner: b, WorkerIdentity: label, RequestIDs: []string{"other"}}
	failedStart := Worker{ID: "failed", WorkerOwner: a, WorkerIdentity: label, RequestIDs: []string{"failed"}}
	s.workers = []*workerRun{{worker: writer}, {worker: reviewer}, {worker: verifier}, {worker: successor}, {worker: other}}
	s.failedStarts[failedStart.ID] = failedStart

	used := func(n int64, state CostState) *CostRecord {
		return &CostRecord{State: state, Runtime: RuntimeCopilot, Tokens: &TokenCounts{InputTokens: 2},
			Credits: &worker.Credits{State: worker.CreditsExact, NanoAIU: &n, Measured: true}}
	}
	add := func(w Worker, id string, cost *CostRecord) {
		s.requests[id] = &requestRun{request: Request{Receipt: Receipt{RequestID: id, WorkerID: w.ID}, Cost: cost}}
	}
	add(writer, "root", used(4, CostMeasured))
	add(writer, "correction", used(1, CostMeasured))
	s.requests["correction"].request.CorrectionRootID = "root"
	add(reviewer, "review", used(3, CostMeasured))
	add(verifier, "verification", used(2, CostPartial))
	add(successor, "restarted", used(1, CostMeasured))
	add(other, "other", used(100, CostMeasured))
	add(failedStart, "failed", nil)
	s.requests["root"].request.Review = &Review{WriterRequestID: "root",
		Reviewers:    []ReviewerResult{{WorkerID: reviewer.ID, RequestID: "review"}},
		Verification: &FindingVerification{WorkerID: verifier.ID, RequestID: "verification"},
	}

	reports := s.runCostReportsLocked([]Worker{writer, reviewer, other}, "", true)
	own := reports[writer.costGroup()]
	if len(reports) != 2 || own.Full.Parts != 6 || own.Full.Measured != 4 || own.Full.Partial != 1 ||
		own.Full.NotReported != 1 || own.Full.Requests != 3 || own.Visible.Parts != 3 {
		t.Fatalf("run reports = %+v", reports)
	}
	if tokens := own.Full.Units[1].PartialTokens; tokens == nil || tokens.InputTokens != 2 {
		t.Fatalf("partial tokens were not separated: %+v", own.Full.Units)
	}
	if credits := own.Full.Units[0].Credits; credits == nil || credits.NanoAIU == nil || *credits.NanoAIU != 11 {
		t.Fatalf("first owner's reconciliation = %+v", own.Full.Units)
	}
	if amount := reports[other.costGroup()].Full.Units[0].Credits.NanoAIU; amount == nil || *amount != 100 {
		t.Fatalf("second owner's credits = %v", amount)
	}
	if legacy := legacyRunCosts(reports); len(legacy) != 0 {
		t.Fatalf("legacy label could mix two owners: %+v", legacy)
	}
	owned := s.runCostReportsLocked([]Worker{writer, reviewer}, a.OwnerID, false)
	if len(owned) != 1 || owned[writer.costGroup()].Full.Parts != 6 {
		t.Fatalf("owner-filtered costs = %+v", owned)
	}
}

func TestRunCostHistoryStaysWithSubmittingOwnerAfterTransfer(t *testing.T) {
	dir := t.TempDir()
	s := budgetTestService(t, dir, &costBackend{script: func(prompt int, req worker.Request) (string, error) {
		return "done", syntheticBudgetCredit(req, int64(prompt))
	}})
	input := budgetTestInput(t)
	input.RunBudget = nil
	input.WorkerOwner.OwnerLabel = "Alice"
	first, err := s.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	if r := budgetTestWait(t, s, first.RequestID); r.Status != completed {
		t.Fatalf("first request = %+v", r)
	}

	bob := WorkerOwner{OwnerID: "owner-b", OwnerLabel: "Bob"}
	second, err := s.Submit(SubmitInput{WorkerID: first.WorkerID, Task: "Take over", WorkerOwner: bob}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	if r := budgetTestWait(t, s, second.RequestID); r.Status != completed {
		t.Fatalf("follow-up = %+v", r)
	}

	// Load the persisted history without opening a runtime.
	restored := newService(t.Context(), dir, "", "")
	if err := restored.readHistory(); err != nil {
		t.Fatal(err)
	}
	for _, service := range []*Service{s, restored} {
		snapshot := service.Snapshot()
		if len(snapshot.RunCostReports) != 2 {
			t.Fatalf("run reports = %+v", snapshot.RunCostReports)
		}
		for group, report := range snapshot.RunCostReports {
			want := map[string]int64{"Alice": 1, "Bob": 2}[report.OwnerLabel]
			for _, sum := range []CostSum{report.Full, snapshot.VisibleRunCost(group)} {
				if sum.Parts != 1 || len(sum.Units) == 0 || sum.Units[0].Credits == nil ||
					sum.Units[0].Credits.NanoAIU == nil || *sum.Units[0].Credits.NanoAIU != want {
					t.Fatalf("%s's costs = %+v, want %d", report.OwnerLabel, sum, want)
				}
			}
		}
		list := service.ListWorkers(bob.OwnerID, false)
		if len(list.RunCostReports) != 1 || len(list.Workers) != 1 {
			t.Fatalf("Bob's worker list = %+v", list)
		}
		if report := list.RunCostReports[list.Workers[0].RunCostGroup]; report.Full.Parts != 1 || report.OwnerLabel != "Bob" {
			t.Fatalf("Bob's filtered costs = %+v", report)
		}
	}
}
