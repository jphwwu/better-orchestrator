package core

import (
	"context"
	"fmt"
	"log"
	"slices"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// settleWorktree makes sure that nothing of the worker's earlier requests can
// still change its worktree: a process the runtime could not end
// (worker.WorktreeHolder) or one that outlived the service that started it
// (worker.LeftoverEnder). It tries again to end them. While it fails, the
// service makes no WIP commit, starts no request and no review, and neither
// removes the worktree nor hands it over. One caller at a time looks, so that
// none ends the processes of the request the other has let start. The caller
// does not hold the service's lock.
func (s *Service) settleWorktree(ctx context.Context, run *workerRun) error {
	run.settling.Lock()
	defer run.settling.Unlock()
	s.mu.Lock()
	holder, restored, snapshot := run.holder, run.restored, run.worker
	s.mu.Unlock()

	if restored {
		if err := s.endLeftovers(ctx, snapshot); err != nil {
			return heldWorktreeError(err)
		}
	}
	if holder != nil {
		if err := holder.EndWorkerProcesses(); err != nil {
			return heldWorktreeError(err)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	run.restored = false
	if run.holder == holder {
		run.holder = nil
	}
	return nil
}

// endLeftovers ends what outlived an earlier service. The adapter does it also
// while its runtime is switched off.
func (s *Service) endLeftovers(ctx context.Context, w Worker) error {
	backend := s.backends.Registered(worker.Runtime(w.Runtime.orDefault()))
	if backend == nil {
		return fmt.Errorf("this service has no %s runtime to check what still runs", w.Runtime.Label())
	}
	ender, ok := backend.(worker.LeftoverEnder)
	if !ok {
		return nil
	}
	return ender.EndLeftoverProcesses(ctx, s.workerDescriptor(w))
}

// endLeftoversInBackground ends early what a crash of the service left, also
// for a worker that gets no further request. What fails is tried again when
// the worker's worktree is used.
func (s *Service) endLeftoversInBackground() {
	s.mu.Lock()
	runs, ids := slices.Clone(s.workers), make([]string, len(s.workers))
	for i, run := range runs {
		ids[i] = run.worker.ID
	}
	s.mu.Unlock()
	s.active.Add(1)
	go func() {
		defer s.active.Done()
		for i, run := range runs {
			if s.context.Err() != nil {
				return
			}
			if err := s.settleWorktree(s.context, run); err != nil {
				log.Printf("worker %s: %v", ids[i], err)
			}
		}
	}()
}

func heldWorktreeError(err error) error {
	return fmt.Errorf("something of the worker's earlier request may still change its worktree: %w", err)
}

// holdWorktree keeps the worktree from any use until settleWorktree could end
// what the session could not.
func (s *Service) holdWorktree(run *workerRun, session worker.Session) {
	holder, ok := session.(worker.WorktreeHolder)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	run.holder = holder
}

// restoresAfterStop reports whether the next request restores the session
// although the service ended its process.
func restoresAfterStop(session worker.Session) bool {
	restorer, ok := session.(worker.StopRestorer)
	return ok && restorer.RestoresAfterStop()
}

// checkWorktreeHandover refuses to hand the worktree of w to a runtime that
// needs a closed directory around it (closesWorktreeParent) when it has none.
// Moving it is no way out: Git refuses that with submodules, and the records of
// the old worker, which keeps the worktree when the start fails, would name a
// path that is gone.
func (s *Service) checkWorktreeHandover(w Worker, next Runtime) error {
	if w.Role != writing || w.Worktree == nil || w.WorktreeRemoved || !s.closesWorktreeParent(next) || ownWorktreeParent(w.Worktree.Path) != "" {
		return nil
	}
	return fmt.Errorf("a %s writer cannot take over a worktree that %s started: it needs one in a closed directory of its own, or a command could put a link in its place. "+
		"Cancel the request and start a new %s writer with base %s", next.Label(), w.Runtime.Label(), next.Label(), w.Worktree.Branch)
}
