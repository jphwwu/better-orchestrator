package core

import (
	"context"
	"errors"
	"log"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// A Codex writer started with simulator_tests gets a tool through which the
// service runs the simulator tests the repository lists in
// .better-orchestrator/simulator-tests (ADR 0013). The list is read from
// the worktree's base commit at each request, so only a commit that existed
// before the request can change it; it needs no confirmation in the TUI
// (docs/decisions.md, Q10).

var errSimulatorTestsOutsideCodexWriters = errors.New("simulator_tests applies only to Codex writing workers: " +
	"Claude Code and OpenCode reach the simulator through their own sandbox with an approval, and a read-only worker runs no tests")

var errTestDatabaseOutsideWriters = errors.New("env_file and allow_localhost apply only to writing workers; " +
	"a read-only worker runs no command of the service that could use them")

// checkWriterOnlyOptions refuses, for a start and a profile alike, the
// options only a writer can use (env file, localhost ports) and the one
// only a Codex writer can use (simulator tests).
func checkWriterOnlyOptions(writer bool, runtime Runtime, envFile string, ports []int, simulatorTests bool) error {
	if !writer && (envFile != "" || len(ports) > 0) {
		return errTestDatabaseOutsideWriters
	}
	if simulatorTests && (!writer || runtime.orDefault() != RuntimeCodex) {
		return errSimulatorTestsOutsideCodexWriters
	}
	return nil
}

// committedSimulatorTests reads the list of a worker started with the
// option from its base commit. A worktree rebuilt after a crash has no
// recorded base commit and gets an empty list, as for trusted commands; a
// list that cannot be read says why. It returns nil without the option.
func committedSimulatorTests(ctx context.Context, w Worker, checkout string) *worker.SimulatorTests {
	if !w.SimulatorTests || w.Role != writing {
		return nil
	}
	if w.Worktree == nil || w.Worktree.Restored || w.Worktree.BaseCommit == "" {
		return &worker.SimulatorTests{Unreadable: "the worktree has no recorded base commit, so the list is not trusted"}
	}

	ctx, cancel := context.WithTimeout(ctx, trustedCommandsTimeout)
	defer cancel()
	list, err := worker.CommittedSimulatorTests(ctx, checkout, w.Worktree.BaseCommit)
	if err != nil {
		log.Printf("read the simulator tests of worker %s: %v", w.ID, err)
		return &worker.SimulatorTests{Unreadable: err.Error()}
	}
	return &list
}
