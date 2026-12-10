package doctor

import (
	"context"
	"errors"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/local"
)

// checkHistory reports what a service start of this build would not restore
// from the state directory, the same check update runs on a new build.
func checkHistory(ctx context.Context, env Environment) []Check {
	if env.History == nil {
		return nil
	}
	report, err := env.History(ctx)
	if report.Failure != "" {
		return []Check{{ID: "history", Status: Fail, Summary: "history: a service start on this build would fail: " + report.Failure}}
	}

	var checks []Check
	for _, problem := range report.Problems {
		id := problem.WorkerID
		if id == "" {
			id = strings.Join(problem.Files, ",")
		}
		check := Check{ID: "history-" + id, Status: Note, Summary: "history: " + problem.String() +
			"; the files stay as they are, so a fixed build reads them again"}
		if problem.RunningWorker != "" {
			check.Status = Fail
			check.Summary = "history: this build would close the running worker " + problem.RunningWorker + ": " + problem.String()
		}
		checks = append(checks, check)
	}
	if err != nil {
		checks = append(checks, Check{ID: "history-service", Status: Note, Summary: "history: not compared with the running service: " + err.Error()})
	}
	if len(checks) == 0 {
		checks = append(checks, Check{ID: "history", Status: OK, Summary: "history: every record restores"})
	}
	return checks
}

// checkBusyWorkers lists the workers a restart of the service would
// interrupt, by the rule update uses to refuse one.
func checkBusyWorkers(ctx context.Context, env Environment) *Check {
	if env.Workers == nil {
		return nil
	}
	workers, err := env.Workers(ctx)
	switch {
	case errors.Is(err, local.ErrServiceNotRunning):
		return &Check{ID: "busy-workers", Status: OK, Summary: "busy workers: no shared service runs"}
	case err != nil:
		return &Check{ID: "busy-workers", Status: Note, Summary: "busy workers: the worker list could not be read: " + err.Error()}
	}

	busy := local.BusyWorkers(workers)
	if len(busy) == 0 {
		return &Check{ID: "busy-workers", Status: OK, Summary: "busy workers: none; a restart is safe"}
	}
	return &Check{ID: "busy-workers", Status: Note, Summary: "busy workers: a restart now interrupts " + strings.Join(busy, "; ") +
		"; update waits for them (update --wait)"}
}
