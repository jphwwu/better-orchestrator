package core

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// endRejectedStart ends the session of a writing worker whose first request
// failed because the provider rejected the model, and discards the worktree
// it leaves unused. Every other outcome passes through unchanged. The worker
// stays in the list with its failed request, whatever happens to the worktree.
// processesEnded is false when the worker's processes could not be ended: one
// may still write to the worktree, so it is kept and the session stays open.
func (s *Service) endRejectedStart(run *workerRun, request *requestRun, session worker.Session, err error, processesEnded bool) (worker.Session, error) {
	var rejected *worker.ModelRejectedError
	if request.request.Sequence != 1 || request.isCanceled() || !errors.As(err, &rejected) {
		return session, err
	}

	s.mu.Lock()
	writes := run.worker.Role == writing && run.worker.Worktree != nil
	s.mu.Unlock()
	if !writes {
		return session, err
	}

	if !processesEnded {
		return session, fmt.Errorf("%w\nThe worktree was kept: a process of the worker may still be running and could change it.", err)
	}

	if session != nil {
		session.Close()
	}

	return nil, s.discardRejectedStart(run, request, err)
}

// discardRejectedStart removes the worktree of a writing worker whose first
// request failed because the model provider rejected the model, like the
// checkout of a failed start. It goes through the same removal as an archive
// cleanup, so it removes the worktree only while it holds nothing of the
// worker's (no changed, untracked or ignored file and no commit of its own),
// no queued request or other worker uses it, and no request but the rejected
// one is active. It returns cause with a line that says whether the worktree
// is gone and, when it is kept, why. The request's session has ended before
// this runs.
func (s *Service) discardRejectedStart(run *workerRun, request *requestRun, cause error) error {
	ctx, cancel := context.WithTimeout(s.context, cleanupTimeout)
	defer cancel()

	if kept := s.removeUnchangedWorktree(ctx, run, request); kept != "" {
		return fmt.Errorf("%w\nThe worktree was kept: %s", cause, kept)
	}

	return fmt.Errorf("%w\nThe worktree had no changes and was removed.", cause)
}

// removeUnchangedWorktree removes the worker's worktree and start branch when
// nothing else uses the worktree and it holds nothing of the worker's. It
// returns why it kept the worktree, or an empty string once it is gone.
func (s *Service) removeUnchangedWorktree(ctx context.Context, run *workerRun, request *requestRun) string {
	s.mu.Lock()
	review := cleanupReview{run: run, worker: run.worker, running: request}
	review.blocked = s.cleanupBlockerLocked(run, request)
	s.mu.Unlock()

	return s.removeReviewedWorktree(ctx, review)
}

// removeReviewedWorktree removes the worktree of review and its start branch
// the way removeUnchangedWorktree does, for a review that is already set up.
func (s *Service) removeReviewedWorktree(ctx context.Context, review cleanupReview) string {
	if review.blocked != "" {
		return review.blocked
	}
	if err := s.settleWorktree(ctx, review.run, review.running); err != nil {
		return err.Error()
	}

	preview, err := s.inspectReview(ctx, review)
	if err != nil {
		return "could not check it for changes: " + err.Error()
	}
	if preview.Blocked != "" {
		return strings.ReplaceAll(preview.Blocked, "\n", "; ")
	}

	if _, err := s.removeInspectedWorktree(ctx, review, preview.Token); err != nil {
		return strings.TrimPrefix(err.Error(), "worktree is no longer eligible: ")
	}

	// The branch goes only while it still points at its base commit, and never
	// for a restored worktree: its base commit is the tip at restore time, and
	// the branch may carry commits from before the crash.
	tree := review.worker.Worktree
	if tree.Restored {
		return ""
	}
	if err := deleteStartBranch(ctx, review.worker.Repository, tree); err != nil {
		log.Printf("worker %s: removed the unchanged worktree but kept its branch %s: %v", review.worker.ID, tree.Branch, err)
	}

	return ""
}
