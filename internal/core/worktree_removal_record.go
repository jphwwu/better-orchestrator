package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
)

// worktreeRemoval is the record of one accepted removal of a worker's
// worktree. It is written before Git runs, so a crash leaves the proof of what
// was accepted. A record without Accepted comes from an older build: it proves
// no authority, is never resumed, and stays as it is until a fresh review and
// acceptance replace it. An older build ignores the added fields and reads the
// record as it always did.
type worktreeRemoval struct {
	Worktree Worktree           `json:"worktree"`
	Removed  bool               `json:"removed"`
	Accepted *removalAcceptance `json:"accepted,omitempty"`
	// Checked is saved with the branch authority only after the final
	// inspection, immediately before Git can remove the worktree.
	Checked bool `json:"checked,omitempty"`
	// BranchRemoved is set once the start branch the acceptance covers is gone.
	BranchRemoved bool `json:"branch_removed,omitempty"`
	// BranchKept says why the accepted branch step stays permanently held.
	BranchKept string `json:"branch_kept,omitempty"`
	// Failed records a refused final check or an unsuccessful removal.
	// A later manual removal grants no authority.
	Failed bool `json:"failed,omitempty"`
}

// removalAcceptance is what the caller was allowed to remove, taken at the
// moment of acceptance, after the last inspection and before any effect.
type removalAcceptance struct {
	// Operation names the actor that owns the record; only it completes it.
	Operation string `json:"operation"`
	// Authority is "cleanup" (the reviewed archive cleanup), "close" or
	// "rejected-start". Only the last two may delete the start branch.
	Authority string `json:"authority"`
	// Head and Token are the inspected HEAD and the review token compared.
	Head  string `json:"head"`
	Token string `json:"token"`
	// BranchTip is the exact object ID of the branch at acceptance.
	BranchTip string `json:"branch_tip,omitempty"`
	// BranchEvidence fingerprints the branch's ref and reflog files at
	// acceptance (see branchEvidence). Without it the branch is never deleted.
	BranchEvidence string `json:"branch_evidence,omitempty"`
	DeleteBranch   bool   `json:"delete_branch,omitempty"`
	// Integrated is the commit of origin/main that held the work of a branch
	// beyond its base. An older build ignores it and keeps such a branch.
	Integrated string `json:"integrated,omitempty"`
}

// permitsBranchRemoval checks that the saved record carries the authority and
// inspected base, or a close's proof that origin/main holds the branch,
// required for a branch deletion, including on startup.
func (a *removalAcceptance) permitsBranchRemoval(tree *Worktree) bool {
	return a.DeleteBranch && a.Operation != "" && a.Token != "" &&
		(a.Authority == removalByClose || a.Authority == removalByRejectedStart) &&
		!tree.Restored && tree.BaseCommit != "" && a.Head != "" && a.BranchTip == a.Head &&
		(a.Head == tree.BaseCommit || a.Integrated != "" && a.Authority == removalByClose)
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
	removal, err := s.loadWorktreeRemoval(worker)
	if err != nil || removal == nil {
		return false, err
	}

	// A missing checkout alone cannot confirm an unchecked acceptance.
	// Pre-acceptance archive records track absence but grant no authority.
	if removal.Accepted != nil && (!removal.Checked || removal.Failed) {
		return removal.Removed, nil
	}
	return removal.Removed || worktreeWasRemoved(worker.Worktree), nil
}

// loadWorktreeRemoval reads the removal record of worker without changing it.
// It returns nil when there is none.
func (s *Service) loadWorktreeRemoval(worker Worker) (*worktreeRemoval, error) {
	tree := worker.Worktree
	if tree == nil {
		return nil, nil
	}

	file := filepath.Join(s.stateDir, worktreeRemovalFilename(worker.ID))
	if info, err := os.Lstat(file); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	} else if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("worktree removal %s is not a regular state file", file)
	}

	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}

	var removal worktreeRemoval
	if err := json.Unmarshal(data, &removal); err != nil {
		return nil, fmt.Errorf("read worktree removal %s: %w", file, err)
	}
	if removal.Worktree != *tree {
		return nil, fmt.Errorf("worktree removal %s does not match the recorded checkout", file)
	}

	return &removal, nil
}

// updateWorktreeRemoval changes the record only while operation still owns it:
// another actor's acceptance, or a legacy record, is never overwritten.
func (s *Service) updateWorktreeRemoval(worker Worker, operation string, update func(*worktreeRemoval)) error {
	removal, err := s.loadWorktreeRemoval(worker)
	if err != nil {
		return err
	}
	if removal == nil || removal.Accepted == nil || removal.Accepted.Operation != operation {
		return errors.New("another operation owns the worktree removal record")
	}
	update(removal)

	return s.writeState(worktreeRemovalFilename(worker.ID), *removal)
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
