package core

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// restoreRestarts runs after worker and removal records have been validated.
// Activation commits the successor before finishRestartLocked checkpoints
// the old request and closes its worker. A crash can leave either step
// missing. Never start another worker or change ownership on disk here.
func (s *Service) restoreRestarts() error {
	successors := make(map[string][]*requestRun)
	for _, next := range s.requests {
		if id := next.request.RestartOf; id != "" {
			successors[id] = append(successors[id], next)
		}
	}
	for _, old := range s.workers {
		w := old.worker
		if s.setAside[w.ID] {
			continue
		}
		for _, id := range w.RequestIDs {
			prior := s.requests[id]
			candidates := successors[id]
			if len(candidates) == 0 {
				continue
			}
			if len(candidates) != 1 {
				s.setWorkerAside(old, fmt.Errorf("restart of %s has multiple successors", id))
				break
			}
			next := candidates[0].request
			if _, failed := s.failedStarts[next.WorkerID]; failed && prior.request.RestartedAs == nil {
				// Includes an interrupted startup whose checkout was given back.
				continue
			}
			link := RestartLink{WorkerID: next.WorkerID, RequestID: next.RequestID}
			if w.Closed && prior.request.RestartedAs != nil && *prior.request.RestartedAs == link &&
				(w.Role == readOnly || w.WorktreeHandedTo == next.WorkerID && w.Worktree == nil) {
				// Completed long ago. The successor may itself have handed over
				// or removed its checkout since then.
				continue
			}
			if err := s.verifyRestart(w, prior.request, next, link); err != nil {
				s.setWorkerAside(old, fmt.Errorf("cannot recover restart of %s as %s: %w", id, next.RequestID, err))
				break
			}
			if s.historyCheck {
				continue
			}
			r := prior.request
			r.RestartedAs = &link
			if w.Role == writing {
				w.Worktree, w.WorktreeHandedTo = nil, next.WorkerID
			}
			if s.closeRecoveredWorker(&w) {
				w.ClosedBy = Coordinator
				if r.CanceledBy.Source == CancelFromTUI {
					w.ClosedBy = User
				}
				w.CloseReason = link.closeReason()
			}
			// Publish both fields in one history batch. Do not serve the old
			// worker as available if the checkpoint failed.
			if err := s.writeRecord(w, r); err != nil {
				return fmt.Errorf("recover restart of %s: %w", id, err)
			}
			old.worker, prior.request = w, r
			break
		}
	}
	return nil
}

func (s *Service) verifyRestart(old Worker, prior, next Request, link RestartLink) error {
	by := prior.CanceledBy
	if prior.Status != canceled || prior.StartedAt.IsZero() || by == nil || by.Action != restartAction || (by.Source != CancelFromCoordinator && by.Source != CancelFromTUI) {
		return errors.New("predecessor was not canceled for restart")
	}
	if (prior.RestartedAs != nil && *prior.RestartedAs != link) || (old.Closed && old.CloseReason != link.closeReason()) {
		return errors.New("predecessor already records a different handover or closure")
	}
	for _, id := range old.RequestIDs {
		r := s.requests[id].request
		// The restart can also have canceled queued follow-ups.
		queuedCancel := r.StartedAt.IsZero() && r.Status == canceled && r.CanceledBy != nil && r.CanceledBy.Action == restartAction
		if r.StartedAt.After(prior.StartedAt) || (r.Sequence > prior.Sequence && !queuedCancel) {
			return errors.New("predecessor has later work")
		}
	}
	run, err := s.workerLocked(next.WorkerID)
	if err != nil || s.setAside[next.WorkerID] || next.StartedAt.IsZero() || next.Sequence != 1 || next.Sender != Coordinator {
		return errors.New("successor is not the first request of an activated worker")
	}
	w := run.worker
	if w.ID == old.ID || w.Repository == "" || w.Repository != old.Repository || w.Role != old.Role || w.ReviewOf != "" || old.ReviewOf != "" {
		return errors.New("restart workers disagree")
	}
	if old.Role == readOnly {
		if old.WorktreeHandedTo != "" || w.AdoptedFrom != "" {
			return errors.New("read-only restart claims a worktree")
		}
		return nil
	}
	if w.AdoptedFrom != old.ID || w.Worktree == nil || w.WorktreeRemoved || old.WorktreeRemoved ||
		(old.Worktree != nil && (*old.Worktree != *w.Worktree || old.WorktreeHandedTo != "")) ||
		(old.Worktree == nil && old.WorktreeHandedTo != w.ID) {
		return errors.New("restart worktree records disagree")
	}
	// verifyWorktree only reads registration and ownership. The preflight
	// must report the same conflicts as a live restore.
	ctx, cancel := context.WithTimeout(s.context, 15*time.Second)
	defer cancel()
	return verifyWorktree(ctx, w.Worktree, w.ID)
}
