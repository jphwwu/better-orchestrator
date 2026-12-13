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

// checkWriterOnlyOptions refuses, for a start and a profile alike, the
// options only a writer can use (env file, localhost ports) and the one
// only a Codex writer can use (simulator tests). The refusals are the
// reasons of the runtime's description, which runtime_capabilities shows.
func (s *Service) checkWriterOnlyOptions(writer bool, runtime Runtime, envFile string, ports []int, simulatorTests bool) error {
	if envFile == "" && len(ports) == 0 && !simulatorTests {
		return nil
	}
	// Starts refuse unknown and unavailable runtimes separately.
	backend, err := s.backendFor(runtime)
	if err != nil {
		return nil
	}
	describer, ok := backend.(worker.Describer)
	if !ok {
		return errors.New(runtimeDescriptionUnavailable(runtime))
	}

	role := worker.ReadOnly
	if writer {
		role = worker.Writing
	}
	capabilities := describer.Describe("", role, worker.Host{})
	if envFile != "" || len(ports) > 0 {
		if reason := capabilities.TestDatabase.Refusal(); reason != "" {
			return errors.New(reason)
		}
	}
	if simulatorTests {
		if reason := capabilities.SimulatorTests.Refusal(); reason != "" {
			return errors.New(reason)
		}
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
