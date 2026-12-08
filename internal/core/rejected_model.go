package core

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// endRejectedStart ends the session of a writing worker whose first request
// failed because the provider rejected the model, and discards the worktree
// it leaves unused. Every other outcome passes through unchanged. The worker
// stays in the list with its failed request, whatever happens to the worktree.
func (s *Service) endRejectedStart(run *workerRun, request *requestRun, session worker.Session, err error) (worker.Session, error) {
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

	if session != nil {
		session.Close()
	}

	return nil, s.discardRejectedStart(run, err)
}

// discardRejectedStart handles a writing worker whose first request failed
// because the model provider rejected the model. No follow-up can work in the
// worktree, so it is removed like the checkout of a failed start, but only
// while it holds nothing of the worker's: no changed, untracked or ignored
// file and no commit of its own. The same checks as an archive cleanup decide
// that. It returns cause with a line that says whether the worktree is gone
// and, when it is kept, why. The request's session has ended before this runs.
func (s *Service) discardRejectedStart(run *workerRun, cause error) error {
	s.mu.Lock()
	w := run.worker
	tree := w.Worktree
	if w.Role != writing || tree == nil || w.WorktreeRemoved || s.removing[tree.Path] {
		s.mu.Unlock()
		return cause
	}

	s.removing[tree.Path] = true
	s.active.Add(1)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.removing, tree.Path)
		s.mu.Unlock()
		s.active.Done()
	}()

	ctx, cancel := context.WithTimeout(s.context, cleanupTimeout)
	defer cancel()

	if kept := s.removeUnchangedWorktree(ctx, run, w); kept != "" {
		return fmt.Errorf("%w\nThe worktree was kept: %s", cause, kept)
	}

	return fmt.Errorf("%w\nThe worktree had no changes and was removed.", cause)
}

// removeUnchangedWorktree removes the worker's worktree and start branch when
// the worktree holds nothing of the worker's. It returns why it kept the
// worktree, or an empty string once it is gone.
func (s *Service) removeUnchangedWorktree(ctx context.Context, run *workerRun, w Worker) string {
	tree := w.Worktree
	preview, err := s.inspectCleanup(ctx, w)
	if err != nil {
		return "could not check it for changes: " + err.Error()
	}
	if preview.Blocked != "" {
		return strings.ReplaceAll(preview.Blocked, "\n", "; ")
	}

	lock, err := lockWorktreeForCleanup(tree, unix.O_CREAT)
	if err != nil {
		return err.Error()
	}
	defer lock.Close()

	record := worktreeRemoval{Worktree: *tree}
	if err := s.writeState(worktreeRemovalFilename(w.ID), record); err != nil {
		return "could not record its removal: " + err.Error()
	}

	// Git refuses a worktree with changes, which backs up the inspection
	// above; the branch goes only while it still points at its base commit.
	if err := rollbackNewWorktree(w.Repository, tree); err != nil {
		if !worktreeWasRemoved(tree) {
			return err.Error()
		}

		log.Printf("worker %s: removed the worktree of a rejected model but kept its branch: %v", w.ID, err)
	}

	s.mu.Lock()
	run.markWorktreeRemoved()
	s.mu.Unlock()

	record.Removed = true
	if err := s.writeState(worktreeRemovalFilename(w.ID), record); err != nil {
		log.Printf("worker %s: record the removed worktree of a rejected model: %v", w.ID, err)
	}

	return ""
}
