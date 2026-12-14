package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
)

type worktreeRemoval struct {
	Worktree Worktree `json:"worktree"`
	Removed  bool     `json:"removed"`
}

// restoreWorktreeRemovals marks the workers whose worktree removal was
// recorded, and completes what a crash left of the directories around the
// worktrees (reconcileWorktreeParent). A removal record that cannot be read goes to unreadable; the
// restore stops when it returns an error.
func (s *Service) restoreWorktreeRemovals(unreadable func(*workerRun, error) error) error {
	for _, run := range s.workers {
		if s.setAside[run.worker.ID] {
			// Its worktree stays as it is, in a closed directory.
			s.repairWorktreeParent(run.worker)
			continue
		}
		removed, err := s.readWorktreeRemoval(run.worker)
		if err != nil {
			if err := unreadable(run, err); err != nil {
				return err
			}
			s.repairWorktreeParent(run.worker)
			continue
		}

		if removed {
			run.markWorktreeRemoved()
		}
		s.repairWorktreeParent(run.worker)
	}

	return nil
}

// repairWorktreeParent runs reconcileWorktreeParent, except in the history
// check, which changes nothing on disk.
func (s *Service) repairWorktreeParent(w Worker) {
	if s.historyCheck {
		return
	}
	if err := s.reconcileWorktreeParent(w); err != nil {
		log.Printf("the directory around the worktree of worker %s: %v", w.ID, err)
	}
}

func (s *Service) readWorktreeRemoval(worker Worker) (bool, error) {
	tree := worker.Worktree
	if tree == nil {
		return false, nil
	}

	file := filepath.Join(s.stateDir, worktreeRemovalFilename(worker.ID))
	if info, err := os.Lstat(file); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	} else if !info.Mode().IsRegular() {
		return false, fmt.Errorf("worktree removal %s is not a regular state file", file)
	}

	data, err := os.ReadFile(file)
	if err != nil {
		return false, err
	}

	var removal worktreeRemoval
	if err := json.Unmarshal(data, &removal); err != nil {
		return false, fmt.Errorf("read worktree removal %s: %w", file, err)
	}
	if removal.Worktree != *tree {
		return false, fmt.Errorf("worktree removal %s does not match the recorded checkout", file)
	}

	// Git may have completed the removal before the service recorded the result.
	return removal.Removed || worktreeWasRemoved(tree), nil
}

func worktreeRemovalFilename(workerID string) string {
	return "worktree-removal-" + workerID + ".json"
}

func worktreeWasRemoved(tree *Worktree) bool {
	_, pathErr := os.Lstat(tree.Path)
	_, gitErr := os.Lstat(tree.GitDir)
	return errors.Is(pathErr, os.ErrNotExist) && errors.Is(gitErr, os.ErrNotExist)
}

func (run *workerRun) markWorktreeRemoved() {
	run.worker.markWorktreeRemoved()
	run.wakeAfterRemoval()
}

func (w *Worker) markWorktreeRemoved() {
	w.WorktreeRemoved = true
	w.LatestActivity = "Worktree removed"
}

func (run *workerRun) wakeAfterRemoval() {
	select {
	case run.wake <- struct{}{}:
	default:
	}
}
