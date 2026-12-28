package core

import (
	"context"
	"errors"
	"fmt"
	"time"
)

type ReadyWorktree struct {
	WorkerID      string `json:"worker_id"`
	WorktreeState string `json:"worktree_state"`
	WorktreePath  string `json:"worktree_path"`
	Branch        string `json:"branch"`
}

// WaitForWorktree observes activation without taking a result or submitting
// work. Provisioning can record a checkout and still roll it back.
func (s *Service) WaitForWorktree(ctx context.Context, workerID, ownerID string) (ReadyWorktree, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		if err := s.waitContextError(ctx); err != nil {
			return ReadyWorktree{}, err
		}
		run, err := s.workerLocked(workerID)
		if err != nil {
			w := s.failedStarts[workerID]
			if w.StartupFailed && !s.setAside[workerID] && (s.privateSession || ownerID != "" && ownerID == w.OwnerID) {
				return ReadyWorktree{}, fmt.Errorf("worker startup did not complete; inspect request %s", w.LatestRequestID)
			}
			return ReadyWorktree{}, err
		}
		w := run.worker
		if !s.privateSession && w.OwnerID != "" && w.OwnerID != ownerID {
			return ReadyWorktree{}, ErrWorkerNotFound
		}
		if w.Role != writing {
			return ReadyWorktree{}, errors.New("only writing workers have an assigned worktree")
		}
		if w.StartupPending {
			s.mu.Unlock()
			select {
			case <-run.startupDone:
			case <-ctx.Done():
			case <-s.context.Done():
			}
			s.mu.Lock()
			continue
		}
		if err := s.checkWorktreeLocked(run); err != nil {
			return ReadyWorktree{}, err
		}

		s.mu.Unlock()
		err = checkReadyWorktree(ctx, w)
		s.mu.Lock()
		if err != nil {
			return ReadyWorktree{}, err
		}
		if err := s.waitContextError(ctx); err != nil {
			return ReadyWorktree{}, err
		}
		if run.worker.Worktree != w.Worktree || run.worker.OwnerID != w.OwnerID {
			return ReadyWorktree{}, errors.New("worktree assignment changed during inspection")
		}
		if err := s.checkWorktreeLocked(run); err != nil {
			return ReadyWorktree{}, err
		}
		return ReadyWorktree{WorkerID: workerID, WorktreeState: "ready", WorktreePath: w.Worktree.Path, Branch: w.Worktree.Branch}, nil
	}
}

func (s *Service) checkWorktreeLocked(run *workerRun) error {
	w := run.worker
	if w.Closed || w.StartupFailed || w.WorktreeRemoved || w.WorktreeHandedTo != "" || w.Worktree == nil || run.restarting != nil {
		return errors.New("writing worktree unavailable")
	}
	if hold := s.workerHoldLocked(w, run); hold != "" {
		return fmt.Errorf("worktree held: %s", hold)
	}
	return nil
}

func checkReadyWorktree(ctx context.Context, w Worker) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	r := inspectRecoveryHead(ctx, w)
	if r.Unavailable != "" || r.GitOperation != "" || r.Branch == "" || r.CurrentBranch != r.Branch || r.Head == "" {
		return errors.New("cannot verify the assigned worktree and branch; inspect request status")
	}
	env, err := reviewGitEnvironment(ctx, r.Path)
	if err != nil {
		return err
	}
	if err := reviewGitCommand(ctx, r.Path, env, "status", "--porcelain", "--ignore-submodules=all", "--untracked-files=no").Run(); err != nil {
		return fmt.Errorf("check worktree status: %w", err)
	}
	return nil
}
