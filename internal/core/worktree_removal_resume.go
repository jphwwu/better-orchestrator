package core

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"
)

// Removal authorities. Only a close and the discard of a rejected start may
// delete the start branch; the reviewed archive cleanup never does.
const (
	removalByCleanup       = "cleanup"
	removalByClose         = "close"
	removalByRejectedStart = "rejected-start"
)

// newRemovalAcceptance builds the proof that is saved before Git runs. The
// branch is marked for deletion only for a close or a rejected start, never for
// a restored worktree, and only while its tip is exactly the base commit.
func newRemovalAcceptance(ctx context.Context, review cleanupReview, tree *Worktree, inspected CleanupPreview, token string) *removalAcceptance {
	accepted := &removalAcceptance{
		Operation: rand.Text(), Authority: review.authority, Head: inspected.Head, Token: token,
	}
	if accepted.Authority == "" {
		accepted.Authority = removalByCleanup
	}
	if tip, err := branchTip(ctx, review.worker.Repository, tree.Branch); err == nil {
		accepted.BranchTip = tip
	}
	accepted.DeleteBranch = review.deleteBranch && !tree.Restored && tree.BaseCommit != "" &&
		accepted.BranchTip == tree.BaseCommit

	return accepted
}

// branchTip returns the object ID of refs/heads/branch, or "" when it does not
// exist.
func branchTip(ctx context.Context, repository, branch string) (string, error) {
	if _, err := os.Stat(repository); err != nil {
		return "", err
	}
	tip, err := gitOutput(ctx, repository, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", nil
	}

	return tip, err
}

// removeAcceptedBranch deletes the branch an acceptance covered, and only
// while it still has the accepted tip: the deletion compares the exact object
// ID in one Git step, so a branch that advanced or was created again is never
// removed. It returns removed when the branch is gone, kept when it stays for
// good (it moved), and an error when Git could not tell, which a later retry may
// settle. It never prunes.
func removeAcceptedBranch(ctx context.Context, repository string, tree *Worktree, accepted *removalAcceptance) (removed bool, kept string, err error) {
	tip, err := branchTip(ctx, repository, tree.Branch)
	if err != nil {
		return false, "", err
	}
	if tip == "" {
		return true, "", nil
	}
	if tip != accepted.BranchTip {
		return false, fmt.Sprintf("the branch moved from %s to %s after the removal was accepted", accepted.BranchTip, tip), nil
	}

	listing, err := gitOutput(ctx, repository, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return false, "", err
	}
	var path string
	for _, line := range strings.Split(listing, "\x00") {
		if value, found := strings.CutPrefix(line, "worktree "); found {
			path = value
		}
		if line == "branch refs/heads/"+tree.Branch {
			return false, "", fmt.Errorf("the branch is checked out at %s", path)
		}
	}

	_, err = gitOutput(ctx, repository, "update-ref", "--no-deref", "-d", "refs/heads/"+tree.Branch, accepted.BranchTip)
	return err == nil, "", err
}

// finishRemovalBranch runs the branch step of an accepted removal and records
// its outcome, as long as operation still owns the record.
func (s *Service) finishRemovalBranch(ctx context.Context, worker Worker, removal worktreeRemoval) {
	tree := worker.Worktree
	removed, kept, err := removeAcceptedBranch(ctx, worker.Repository, tree, removal.Accepted)
	switch {
	case err != nil:
		log.Printf("worker %s: removed the worktree but kept its branch %s: %v", worker.ID, tree.Branch, err)
		return
	case kept != "":
		log.Printf("worker %s: kept its branch %s: %s", worker.ID, tree.Branch, kept)
	}
	err = s.updateWorktreeRemoval(worker, removal.Accepted.Operation, func(record *worktreeRemoval) {
		record.Removed = true
		record.BranchRemoved = removed
		record.BranchKept = kept
	})
	if err != nil {
		log.Printf("worker %s: could not record the branch step of its removal: %v", worker.ID, err)
	}
}

// resumeAcceptedRemovals runs once at service start. For every accepted
// removal whose worktree is already gone it checks again that nothing uses the
// branch and finishes the branch step the acceptance covered. It never removes
// a worktree and never widens what was accepted: a record without proof, a
// worktree that is still there and a half-removed one are kept, and the reason
// shows in the cleanup preview.
func (s *Service) resumeAcceptedRemovals() {
	if s.historyCheck {
		return
	}
	s.mu.Lock()
	runs := make([]*workerRun, 0, len(s.workers))
	for _, run := range s.workers {
		if !s.setAside[run.worker.ID] && run.worker.Worktree != nil && run.worker.Role == writing {
			runs = append(runs, run)
		}
	}
	s.mu.Unlock()

	for _, run := range runs {
		s.resumeAcceptedRemoval(run)
	}
}

func (s *Service) resumeAcceptedRemoval(run *workerRun) {
	s.mu.Lock()
	worker := run.worker
	busy := s.removing[worker.Worktree.Path]
	s.mu.Unlock()
	if busy {
		return
	}

	removal, err := s.loadWorktreeRemoval(worker)
	if err != nil || removal == nil {
		return
	}
	if phase, note := removalPhase(worker, removal); phase != removalBranchPending {
		if note != "" {
			log.Printf("worker %s: %s", worker.ID, note)
		}
		return
	}

	ctx, cancel := context.WithTimeout(s.context, cleanupTimeout)
	defer cancel()
	if err := s.settleWorktree(ctx, run, nil); err != nil {
		log.Printf("worker %s: kept its branch %s, because the worktree is not settled: %v", worker.ID, worker.Worktree.Branch, err)
		return
	}
	if _, err := os.Stat(worker.Repository); err == nil {
		registered, err := worktreeRegisteredAt(ctx, worker.Repository, worker.Worktree.Path)
		if err != nil || registered {
			log.Printf("worker %s: kept its branch %s: Git still registers the worktree or could not be asked (%v)", worker.ID, worker.Worktree.Branch, err)
			return
		}
	}
	s.finishRemovalBranch(ctx, worker, *removal)
}

type removalPhaseKind int

const (
	removalComplete removalPhaseKind = iota
	// removalBranchPending: the worktree is gone and the accepted branch step is open.
	removalBranchPending
	// removalHeld: nothing is resumed; the note says why.
	removalHeld
)

// removalPhase classifies a removal record against what is on disk, without
// changing anything. The note is "" for a finished record.
func removalPhase(worker Worker, removal *worktreeRemoval) (removalPhaseKind, string) {
	tree := worker.Worktree
	_, pathErr := os.Lstat(tree.Path)
	_, gitErr := os.Lstat(tree.GitDir)
	pathGone, gitGone := errors.Is(pathErr, os.ErrNotExist), errors.Is(gitErr, os.ErrNotExist)
	gone := pathGone && gitGone

	if removal.Accepted == nil {
		if gone {
			return removalComplete, ""
		}
		return removalHeld, "An earlier removal was recorded without an accepted action. It is not resumed: review the cleanup again and accept it."
	}

	switch {
	case gone:
		switch {
		case removal.BranchKept != "":
			return removalComplete, "Branch " + tree.Branch + " was kept: " + removal.BranchKept + "."
		case removal.Accepted.DeleteBranch && !removal.BranchRemoved:
			return removalBranchPending, "The worktree is gone; deleting branch " + tree.Branch + " is still open and is retried at the next service start."
		}
		return removalComplete, ""
	case removal.Removed:
		return removalHeld, "The removal was recorded as done, but " + tree.Path + " or its Git registration exists again. It is kept."
	case pathGone:
		return removalHeld, fmt.Sprintf("An accepted removal stopped after the checkout directory was deleted. Git still has its registration at %s. Nothing was resumed: check it with `git worktree list` and remove it by hand.", tree.GitDir)
	case gitGone:
		return removalHeld, fmt.Sprintf("An accepted removal stopped after Git dropped its registration, but %s remains and may hold files. Nothing was resumed: inspect it and remove it by hand.", tree.Path)
	}

	return removalHeld, "An accepted removal did not finish. Nothing was resumed: review the cleanup again to remove it."
}

// removalNote explains an open removal record for the cleanup preview. It reads
// the record and changes nothing.
func (s *Service) removalNote(worker Worker) string {
	removal, err := s.loadWorktreeRemoval(worker)
	if err != nil || removal == nil {
		return ""
	}
	_, note := removalPhase(worker, removal)

	return note
}
