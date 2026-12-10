package doctor

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestDoctorNamesTheRecordsTheBuildCouldNotRestore(t *testing.T) {
	f := newFixture(t)
	f.env.History = func(context.Context) (local.HistoryReport, error) {
		return local.HistoryReport{Problems: []local.HistoryReportProblem{{HistoryProblem: core.HistoryProblem{
			WorkerID: "worker_SETASIDE", Files: []string{"request_A.json"}, Reason: "worker role and checkout disagree"}}}}, nil
	}

	check := f.check(Run(context.Background(), f.env), "history-worker_SETASIDE")

	if check.Status != Note || !strings.Contains(check.Summary, "worker_SETASIDE") || !strings.Contains(check.Summary, "request_A.json") ||
		!strings.Contains(check.Summary, "worker role and checkout disagree") {
		t.Fatalf("history check = %+v", check)
	}
}

func TestDoctorFailsWhenAServiceStartWouldFail(t *testing.T) {
	f := newFixture(t)
	f.env.History = func(context.Context) (local.HistoryReport, error) {
		return local.HistoryReport{Failure: "restore history: permission denied"}, nil
	}

	report := Run(context.Background(), f.env)

	if check := f.check(report, "history"); check.Status != Fail || !strings.Contains(check.Summary, "permission denied") || report.OK {
		t.Fatalf("history check = %+v, report ok %t", check, report.OK)
	}
}

func TestDoctorSaysWhenTheWholeHistoryRestores(t *testing.T) {
	f := newFixture(t)
	f.env.History = func(context.Context) (local.HistoryReport, error) { return local.HistoryReport{}, nil }

	if check := f.check(Run(context.Background(), f.env), "history"); check.Status != OK {
		t.Fatalf("history check = %+v", check)
	}
}

func TestDoctorListsTheWorkersUpdateWouldWaitFor(t *testing.T) {
	f := newFixture(t)
	f.env.Workers = func(context.Context) (core.WorkerList, error) {
		return core.WorkerList{Workers: []core.Worker{
			{ID: "w-ready", Status: "ready"},
			{ID: "w-failed", Status: "failed"},
			{ID: "w-working", Status: "working"},
			{ID: "w-loop", Status: "ready", InCorrectionLoop: true},
		}}, nil
	}

	check := f.check(Run(context.Background(), f.env), "busy-workers")

	if check.Status != Note || !strings.Contains(check.Summary, "w-working: working") ||
		!strings.Contains(check.Summary, "w-loop: ready, in an active correction loop") ||
		strings.Contains(check.Summary, "w-ready") || strings.Contains(check.Summary, "w-failed") {
		t.Fatalf("busy workers = %+v", check)
	}
}

func TestDoctorSaysARestartIsSafeWithoutBusyWorkers(t *testing.T) {
	f := newFixture(t)
	f.env.Workers = func(context.Context) (core.WorkerList, error) {
		return core.WorkerList{Workers: []core.Worker{{ID: "w-ready", Status: "ready"}}}, nil
	}

	if check := f.check(Run(context.Background(), f.env), "busy-workers"); check.Status != OK || !strings.Contains(check.Summary, "restart is safe") {
		t.Fatalf("busy workers = %+v", check)
	}
}

func TestDoctorReadsNoWorkersWithoutARunningService(t *testing.T) {
	f := newFixture(t)
	f.env.Workers = func(context.Context) (core.WorkerList, error) {
		return core.WorkerList{}, fmt.Errorf("connect: %w", local.ErrServiceNotRunning)
	}

	if check := f.check(Run(context.Background(), f.env), "busy-workers"); check.Status != OK || !strings.Contains(check.Summary, "no shared service runs") {
		t.Fatalf("busy workers = %+v", check)
	}
}
