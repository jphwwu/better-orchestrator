package core

import (
	"context"
	"errors"
	"log"
	"os"
	"slices"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// ownedSessions lists the backend-stored sessions a worker owns.
func (w Worker) ownedSessions() []string {
	ids := slices.Clone(w.AbandonedSessionIDs)
	if id := w.NativeSessionID; id != "" && !slices.Contains(ids, id) {
		ids = append(ids, id)
	}

	return ids
}

// sessionDeletion is the outcome of one attempt to delete owned sessions.
type sessionDeletion struct {
	attempted []string
	remaining []string
}

// forget drops the sessions the attempt removed from a worker's ownership.
// The sessions that remain stay owned for a later attempt.
func (r sessionDeletion) forget(w *Worker) bool {
	removed := slices.DeleteFunc(slices.Clone(r.attempted), func(id string) bool {
		return slices.Contains(r.remaining, id)
	})
	if len(removed) == 0 {
		return false
	}

	if slices.Contains(removed, w.NativeSessionID) {
		w.NativeSessionID = ""
	}
	w.AbandonedSessionIDs = slices.DeleteFunc(slices.Clone(w.AbandonedSessionIDs), func(id string) bool {
		return slices.Contains(removed, id)
	})
	if len(w.AbandonedSessionIDs) == 0 {
		w.AbandonedSessionIDs = nil
	}
	w.NativeSessionRevision++
	return true
}

// deleteOwnedSessions deletes the stored sessions a worker owns. A live
// session that can still reach its backend removes them over its own
// connection; otherwise the backend reaches its storage without one. The
// service context and worker.StoredSessionDeletionTimeout bound the attempt.
func (s *Service) deleteOwnedSessions(w Worker, session worker.Session) sessionDeletion {
	removal := sessionDeletion{attempted: w.ownedSessions()}
	if len(removal.attempted) == 0 {
		return removal
	}

	ctx, cancel := context.WithTimeout(s.context, worker.StoredSessionDeletionTimeout)
	defer cancel()

	removal.remaining = removal.attempted
	if live, ok := session.(worker.SessionDeleter); ok && session.Reusable() {
		removal.remaining = live.DeleteStoredSessions(ctx, removal.attempted)
	} else if backend, err := s.backendFor(w.Runtime); err == nil && ctx.Err() == nil {
		if store, ok := backend.(worker.SessionStore); ok {
			checkout := workerCheckout(w)
			if w.ReviewOf != "" || w.WorktreeHandedTo != "" || (w.AdoptedFrom != "" && w.Worktree == nil) {
				// A restart may be retrying deletion after the snapshot is gone,
				// this worker handed its worktree to the worker a restart
				// started, or as that worker failed to start and gave it back.
				// Give the backend an empty directory for that call, never the
				// source checkout or another worker's worktree.
				checkout = s.reviewDirectory(w.ID)
				if err := os.Mkdir(checkout, 0700); err == nil {
					defer os.Remove(checkout)
				} else if !errors.Is(err, os.ErrExist) {
					return removal
				}
			}
			removal.remaining = store.DeleteStoredSessions(ctx, s.workerDescriptor(w), checkout, removal.attempted)
		}
	}

	if len(removal.remaining) != 0 {
		log.Printf("worker %s keeps %d stored sessions for a later removal", w.ID, len(removal.remaining))
	}
	return removal
}

func workerCheckout(w Worker) string {
	if w.Worktree != nil {
		return w.Worktree.Path
	}

	return w.Repository
}

// recordSessionOwnership persists the adapter's account of its owned sessions
// before a start or replacement can proceed.
func (s *Service) recordSessionOwnership(run *workerRun, request *requestRun, id string, abandoned []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	pending := run.worker
	pending.NativeSessionID = id
	pending.AbandonedSessionIDs = slices.Clone(abandoned)
	pending.NativeSessionRevision++
	if err := s.persist(pending, request.request); err != nil {
		return err
	}

	run.worker = pending
	return nil
}

// deleteClosedWorkerSessions removes a closed worker's stored sessions and
// records the ones that remain.
func (s *Service) deleteClosedWorkerSessions(run *workerRun, session worker.Session) {
	s.mu.Lock()
	closed := run.worker
	s.mu.Unlock()

	removal := s.deleteOwnedSessions(closed, session)

	s.mu.Lock()
	defer s.mu.Unlock()

	updated := run.worker
	if !removal.forget(&updated) {
		return
	}
	if err := s.persist(updated, s.requests[updated.LatestRequestID].request); err != nil {
		log.Printf("record removed sessions of worker %s: %v", updated.ID, err)
		return
	}

	run.worker = updated
}

// deleteFailedStartSessions removes the stored sessions a failed start still
// owns and records the ones that remain.
func (s *Service) deleteFailedStartSessions(workerID string) {
	s.mu.Lock()
	failedStart := s.failedStarts[workerID]
	s.mu.Unlock()

	removal := s.deleteOwnedSessions(failedStart, nil)

	s.mu.Lock()
	defer s.mu.Unlock()

	updated := s.failedStarts[workerID]
	if !removal.forget(&updated) {
		return
	}
	if err := s.persist(updated, s.requests[updated.LatestRequestID].request); err != nil {
		log.Printf("record removed sessions of failed start %s: %v", workerID, err)
		return
	}

	s.failedStarts[workerID] = updated
}

// retireFailedStartCheckout retries removing the checkout and branch a failed
// start left behind, whether its rollback failed or a crash came before the
// checkout was recorded, and records the result.
func (s *Service) retireFailedStartCheckout(workerID string) {
	s.mu.Lock()
	failedStart := s.failedStarts[workerID]
	s.mu.Unlock()

	err := s.rollBackStart(&failedStart)
	if err != nil {
		log.Printf("failed start %s keeps its checkout: %v", workerID, err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	updated := s.failedStarts[workerID]
	if !failedStart.WorktreeRemoved && (failedStart.Worktree == nil || updated.Worktree != nil) {
		return
	}
	updated.Worktree, updated.WorktreeRemoved = failedStart.Worktree, failedStart.WorktreeRemoved
	if err := s.persist(updated, s.requests[updated.LatestRequestID].request); err != nil {
		log.Printf("record removed checkout of failed start %s: %v", workerID, err)
		return
	}

	s.failedStarts[workerID] = updated
}

// retryLeftoverCleanup retries, one worker at a time in the background,
// removing the stored sessions that closed workers and failed starts still
// own after a restart, and the checkouts failed starts left behind. Neither
// can run again, so nothing else retires them. Open workers keep their
// sessions for recovery.
func (s *Service) retryLeftoverCleanup() {
	// Workers set aside at the restore keep their sessions and checkouts.
	var closed []*workerRun
	for _, run := range s.workers {
		if run.worker.Closed && !s.setAside[run.worker.ID] && len(run.worker.ownedSessions()) != 0 {
			closed = append(closed, run)
		}
	}
	var failedStarts []string
	for id, failedStart := range s.failedStarts {
		if !s.setAside[id] && len(failedStart.ownedSessions()) != 0 {
			failedStarts = append(failedStarts, id)
		}
	}
	var leftoverCheckouts []string
	for id, failedStart := range s.failedStarts {
		if !s.setAside[id] && failedStart.Role == writing && !failedStart.WorktreeRemoved {
			leftoverCheckouts = append(leftoverCheckouts, id)
		}
	}
	if len(closed) == 0 && len(failedStarts) == 0 && len(leftoverCheckouts) == 0 {
		return
	}

	s.active.Add(1)
	go func() {
		defer s.active.Done()

		for _, run := range closed {
			if s.context.Err() != nil {
				return
			}
			s.deleteClosedWorkerSessions(run, nil)
		}
		for _, id := range failedStarts {
			if s.context.Err() != nil {
				return
			}
			s.deleteFailedStartSessions(id)
		}
		for _, id := range leftoverCheckouts {
			if s.context.Err() != nil {
				return
			}
			s.retireFailedStartCheckout(id)
		}
	}()
}
