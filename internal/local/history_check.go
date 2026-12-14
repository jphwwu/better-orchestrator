package local

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// HistoryReport is what the history check of this build found in a state
// directory.
type HistoryReport struct {
	MigrationBackup string `json:"migration_backup,omitempty"`
	// Failure says why a service start on this build would fail.
	Failure string `json:"failure,omitempty"`
	// Problems is what a start on this build would not restore.
	Problems []HistoryReportProblem `json:"problems,omitempty"`
}

// HistoryReportProblem is one problem of a HistoryReport.
type HistoryReportProblem struct {
	core.HistoryProblem
	// RunningWorker is the worker the running service holds open that a
	// restart on this build would close.
	RunningWorker string `json:"running_worker,omitempty"`
}

// OK reports that a restart on this build keeps every worker the running
// service holds open.
func (r HistoryReport) OK() bool {
	return r.Failure == "" && !slices.ContainsFunc(r.Problems, func(p HistoryReportProblem) bool { return p.RunningWorker != "" })
}

// CheckHistory reads dir the way a service start on this build would, without
// the service lock, a write or a change to a checkout, and compares the
// result with the running service. An error means the running service's
// workers could not be read for that comparison.
func CheckHistory(ctx context.Context, dir string) (HistoryReport, error) {
	return checkHistory(ctx, dir, listRunningWorkers)
}

func checkHistory(ctx context.Context, dir string, running func(context.Context, string) (core.WorkerList, error)) (HistoryReport, error) {
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		// A start creates the state directory and has no history to restore.
		return HistoryReport{}, nil
	}
	problems, backup, err := core.CheckHistoryMigration(dir)
	if err != nil {
		return HistoryReport{Failure: err.Error()}, nil
	}
	report := HistoryReport{MigrationBackup: backup}
	for _, problem := range problems {
		report.Problems = append(report.Problems, HistoryReportProblem{HistoryProblem: problem})
	}
	if len(problems) == 0 {
		return report, nil
	}

	workers, err := running(ctx, dir)
	if errors.Is(err, errUnreachable) {
		// No service runs, so a restart closes nothing.
		return report, nil
	}
	if err != nil {
		return report, fmt.Errorf("read the running service's workers: %w", err)
	}
	for i := range report.Problems {
		report.Problems[i].RunningWorker = openWorkerOf(report.Problems[i].HistoryProblem, workers)
	}
	return report, nil
}

// openWorkerOf returns the worker of the running service that problem
// concerns, by its ID or one of its request records, or "".
func openWorkerOf(problem core.HistoryProblem, workers core.WorkerList) string {
	for _, worker := range workers.Workers {
		if problem.WorkerID != "" && problem.WorkerID == worker.ID {
			return worker.ID
		}
		for _, file := range problem.Files {
			id := strings.TrimSuffix(file, ".json")
			if id == worker.LatestRequestID || slices.Contains(worker.RequestIDs, id) {
				return worker.ID
			}
		}
	}
	return ""
}

// ErrServiceNotRunning marks a call that found no service on its socket.
var ErrServiceNotRunning = errUnreachable

// RunningWorkers lists the open workers of the service in dir. It never
// starts a service: without one it returns ErrServiceNotRunning.
func RunningWorkers(ctx context.Context, dir string) (core.WorkerList, error) {
	return listRunningWorkers(ctx, dir)
}

func listRunningWorkers(ctx context.Context, dir string) (core.WorkerList, error) {
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return clientForDirectory(dir, coordinator).List(probe, true)
}

// Write prints the report: why a start would fail, or each worker and record
// a start would not restore.
func (r HistoryReport) Write(out io.Writer) {
	if r.Failure != "" {
		fmt.Fprintf(out, "A service start on this build would fail: %s\n", r.Failure)
		return
	}
	if len(r.Problems) == 0 {
		fmt.Fprintln(out, "Every record restores.")
	}
	if r.MigrationBackup != "" {
		fmt.Fprintf(out, "The next service start will migrate the history and back up the original records to %s.\n", r.MigrationBackup)
	}
	for _, problem := range r.Problems {
		if problem.RunningWorker != "" {
			fmt.Fprintf(out, "Would close the running worker %s: %s\n", problem.RunningWorker, problem.HistoryProblem)
		} else {
			fmt.Fprintf(out, "Not restored: %s\n", problem.HistoryProblem)
		}
	}
}
