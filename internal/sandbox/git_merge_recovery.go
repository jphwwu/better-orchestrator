package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Paths is the NUL-delimited list that prepareInterruptedAbort can stage
// without picking up edits that were already present before merge-recursive.
// Keep it in bytes so the journal preserves arbitrary Git path names.
type brokerMergeRecord struct {
	Ours, Theirs, Base string
	Paths              []byte
}

func (s *brokerStepState) recoverMerge(b *gitBroker, head string) error {
	merge := s.process.Merge
	gitDir := b.metadata.GitDir
	data, err := os.ReadFile(filepath.Join(gitDir, "MERGE_HEAD"))
	pending := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("check MERGE_HEAD after the Git broker's interrupted merge: %w", err)
	}
	if pending && strings.TrimSpace(string(data)) != merge.Theirs {
		return fmt.Errorf("MERGE_HEAD changed during the Git broker's interrupted merge. Check the merge at %q before trying again", b.checkout)
	}

	if head != merge.Ours {
		if s.process.Before == nil || *s.process.Before != merge.Ours {
			return fmt.Errorf("the assigned branch moved to %s during the Git broker's interrupted merge. Check git log and git status in %q before trying again", head, b.checkout)
		}
		parents, err := b.parents(head)
		if err != nil {
			return fmt.Errorf("check the interrupted merge commit's parents: %w", err)
		}
		if !slices.Equal(parents, []string{merge.Ours, merge.Theirs}) {
			return fmt.Errorf("the assigned branch moved to %s, which does not have the recorded merge parents %s and %s", head, merge.Ours, merge.Theirs)
		}
		if err := s.recoverCommitIndex(b, head); err != nil {
			return errors.Join(err, s.releaseIndexLock())
		}
		return removeRecoveredMergeRecords(gitDir)
	}

	private := filepath.Join(s.dir, "index")
	index := filepath.Join(gitDir, "index")
	switch {
	case s.process.Kind == abortMerge:
		if pending {
			return nil // The merge is still open and can be aborted again.
		}
		if _, err := os.Lstat(private + ".lock"); !errors.Is(err, os.ErrNotExist) {
			return s.reportMergeRepair(b.checkout, fmt.Sprintf("the interrupted merge abort removed MERGE_HEAD but left its private index locked at %q", private+".lock"))
		}
		if _, err := os.Lstat(private); errors.Is(err, os.ErrNotExist) {
			return s.reportMergeRepair(b.checkout, fmt.Sprintf("the private index at %q is missing after the interrupted merge abort", private))
		} else if err != nil {
			return err
		}
		if err := s.requireMergeIndexLock(b.checkout); err != nil {
			return err
		}
		if err := publishMergeIndex(index, private); err != nil {
			return fmt.Errorf("publish the interrupted merge abort's index: %w", err)
		}
		return removeRecoveredMergeRecords(gitDir)
	case s.process.Kind == mergeBase:
		if err := s.requireMergeIndexLock(b.checkout); err != nil {
			return err
		}
		// If merge-recursive stopped before installing its private index,
		// this is the last index it completed. As on a signal, the recorded
		// paths let abort pick up partial writes to the checkout.
		if err := publishMergeIndex(index, private); err != nil {
			return err
		}
		b.metadata.MergeBase = merge.Base
		return b.recordMerge(merge.Ours, merge.Theirs, string(merge.Paths), true)
	default:
		// A commit of an already pending merge did not move HEAD. Keep the
		// pending merge and its public index as they stood before the commit.
		return nil
	}
}

func (s *brokerStepState) requireMergeIndexLock(checkout string) error {
	owned, err := s.ownsIndexLock()
	if err != nil {
		return err
	}
	if !owned {
		return s.reportMergeRepair(checkout, fmt.Sprintf("the Git broker no longer owns %q", s.indexLock()))
	}
	return nil
}

func (s *brokerStepState) reportMergeRepair(checkout, reason string) error {
	return errors.Join(fmt.Errorf("%s. Inspect the worktree with git -C %q status --short and git -C %q diff --cached. After repairing the staged state and confirming no Git runs here, remove %q and try again",
		reason, checkout, checkout, filepath.Join(s.dir, brokerJournal)), s.releaseIndexLock())
}

func removeRecoveredMergeRecords(gitDir string) error {
	for _, name := range []string{"MERGE_HEAD", "MERGE_MODE", "MERGE_MSG", mergeParentsFile, mergeRecoveryFile} {
		if err := removeBrokerFile(filepath.Join(gitDir, name)); err != nil {
			return fmt.Errorf("remove the finished merge record %s: %w", name, err)
		}
	}
	return nil
}
