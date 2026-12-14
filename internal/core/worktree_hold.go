package core

import (
	"context"
	"fmt"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// settleWorktree makes sure that nothing of the worker's earlier requests can
// still change its worktree: a process the runtime could not end
// (worker.WorktreeHolder) or one that outlived the service that started it
// (worker.LeftoverEnder). It tries again to end them. While it fails, the
// service makes no WIP commit, starts no request and no review, and neither
// removes the worktree nor hands it over. The caller does not hold the lock.
func (s *Service) settleWorktree(ctx context.Context, run *workerRun) error {
	s.mu.Lock()
	holder, restored, snapshot := run.holder, run.restored, run.worker
	s.mu.Unlock()

	if restored {
		if ender, ok := s.backends.Registered(worker.Runtime(snapshot.Runtime.orDefault())).(worker.LeftoverEnder); ok {
			if err := ender.EndLeftoverProcesses(ctx, s.workerDescriptor(snapshot)); err != nil {
				return heldWorktreeError(err)
			}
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
