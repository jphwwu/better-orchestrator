package core

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func (s *Service) startWorker(run *workerRun, admitted Worker, request *requestRun, sourceUse *os.File, snapshot *reviewSnapshot) {
	defer s.active.Done()
	defer close(run.stopped)
	defer s.removeReviewSnapshot(admitted)
	startup, cancel := context.WithCancel(s.context)
	stop := context.AfterFunc(request.cancelContext, cancel)
	provisioned, session, info, err := s.provisionWorker(startup, run, admitted, request, snapshot)
	if err == nil {
		err = s.activateStart(startup, run, provisioned, request, session, info)
	}
	stop()
	cancel()

	if err == nil {
		s.releaseSourceCheckout(admitted.Repository)
		s.run(run, provisioned, sourceUse, session)
		return
	}

	// The failed start never runs again, so it retires the stored sessions it
	// owns now and keeps any that remain on record for a later attempt.
	s.mu.Lock()
	failedStart := run.worker
	s.mu.Unlock()
	removal := s.deleteOwnedSessions(failedStart, session)
	if session != nil {
		session.Close()
	}
	var rollbackErr error
	if adopted := run.adopt; adopted != nil {
		// The handed-over worktree goes back to the restarted worker.
		if err := adoptWorktree(adopted.tree, adopted.from); err != nil {
			rollbackErr = fmt.Errorf("return the worktree to worker %s: %w", adopted.from, err)
		}
		provisioned.Worktree = nil
	} else if tree := provisioned.Worktree; tree != nil {
		rollbackErr = rollbackNewWorktree(admitted.Repository, tree)
		provisioned.WorktreeRemoved = rollbackErr == nil
	} else if provisioned.Role == writing {
		// A checkout whose own rollback failed inside createWorktree is not
		// recorded yet; rebuild it from disk when it is provably ours.
		leftover := failedStart
		rollbackErr = s.rollBackStart(&leftover)
		provisioned.Worktree, provisioned.WorktreeRemoved = leftover.Worktree, leftover.WorktreeRemoved
	}

	s.removeDiffSnapshot(admitted)
	sourceUse.Close()
	s.releaseSourceCheckout(admitted.Repository)

	s.finishStartupFailure(run, provisioned, request, err, rollbackErr, removal)
}

func (s *Service) provisionWorker(ctx context.Context, run *workerRun, provisioned Worker, request *requestRun, snapshot *reviewSnapshot) (Worker, worker.Session, worker.OpenInfo, error) {
	if err := ctx.Err(); err != nil {
		return provisioned, nil, worker.OpenInfo{}, err
	}

	checkout := provisioned.Repository
	if snapshot != nil {
		if err := s.writeReviewSnapshot(ctx, provisioned, snapshot); err != nil {
			return provisioned, nil, worker.OpenInfo{}, fmt.Errorf("prepare review snapshot: %w", err)
		}
		// State paths may use a symlink such as /tmp on macOS. The runtime
		// checks its effective working directory against the canonical path.
		resolved, err := filepath.EvalSymlinks(checkout)
		if err != nil {
			return provisioned, nil, worker.OpenInfo{}, fmt.Errorf("resolve review snapshot: %w", err)
		}
		checkout, provisioned.Repository = resolved, resolved
	}
	if provisioned.DiffBase != nil && snapshot == nil {
		s.showStartActivity(run, "Capturing the diff since "+provisioned.DiffBase.Ref)
		diff, err := s.writeDiffSnapshot(ctx, provisioned, checkout)
		if err != nil {
			return provisioned, nil, worker.OpenInfo{}, fmt.Errorf("prepare diff snapshot: %w", err)
		}
		provisioned.DiffBase = diff
		s.showStartActivity(run, provisioned.LatestActivity)
	}
	if provisioned.Role == writing {
		var tree *Worktree
		var err error
		if run.adopt != nil {
			adopted := run.adopt.tree
			tree = &adopted
			provisioned.AdoptedFrom = run.adopt.from
		} else {
			tree, err = s.createWorktree(context.WithoutCancel(ctx), checkout, provisioned.ID, run.base)
		}
		if err != nil {
			return provisioned, nil, worker.OpenInfo{}, err
		}

		provisioned.Worktree = tree
		checkout = tree.Path
		s.mu.Lock()
		pending := run.worker
		pending.Worktree, pending.AdoptedFrom = tree, provisioned.AdoptedFrom
		err = s.persist(pending, request.request)
		if err == nil {
			run.worker = pending
		}
		s.mu.Unlock()
		if err != nil {
			return provisioned, nil, worker.OpenInfo{}, fmt.Errorf("record assigned checkout: %w", err)
		}
		// The record names the handed-over worktree and its source before the
		// new worker owns it, so recovery after a crash can give it back.
		if run.adopt != nil {
			if err := adoptWorktree(*tree, provisioned.ID); err != nil {
				return provisioned, nil, worker.OpenInfo{}, err
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return provisioned, nil, worker.OpenInfo{}, err
	}

	backend, err := s.backendFor(provisioned.Runtime)
	if err != nil || !backend.PreparesAtStart() {
		return provisioned, nil, worker.OpenInfo{}, err
	}

	descriptor, err := s.startupDescriptor(provisioned)
	if err != nil {
		return provisioned, nil, worker.OpenInfo{}, err
	}

	startup, cancel := context.WithTimeout(ctx, worker.StartupTimeout)
	defer cancel()

	descriptor.RecordSession = func(id string) error { return s.recordSessionOwnership(run, request, id, nil) }
	session, info, err := backend.Open(s.context, startup, descriptor, checkout, "")
	return provisioned, session, info, err
}

// showStartActivity says what a starting worker is doing, unless a cancel
// already set its own activity.
func (s *Service) showStartActivity(run *workerRun, activity string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if run.worker.Status == queued {
		run.worker.LatestActivity = activity
	}
}

func (s *Service) startupDescriptor(w Worker) (worker.Descriptor, error) {
	if w.ReviewOf == "" {
		return s.workerDescriptor(w), nil
	}

	directories, err := s.checkedReadDirectories(w)
	if err != nil {
		return worker.Descriptor{}, fmt.Errorf("check inherited read paths: %w", err)
	}

	return s.describeWorker(w, directories), nil
}

func (s *Service) activateStart(ctx context.Context, run *workerRun, provisioned Worker, request *requestRun, session worker.Session, info worker.OpenInfo) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return err
	}
	if err := request.cancelContext.Err(); err != nil {
		return err
	}

	started := run.worker
	started.Worktree = provisioned.Worktree
	started.DiffBase = provisioned.DiffBase
	started.Provider, started.EffectiveModel = info.Provider, info.Model
	started.NativeSessionID = info.SessionID
	started.StartupPending = false
	started.Status, started.LatestActivity = working, "Starting request"

	outcome := request.request
	outcome.Status, outcome.StartedAt = working, time.Now()
	if err := s.persist(started, outcome); err != nil {
		return fmt.Errorf("record provisioned worker: %w", err)
	}

	run.worker, request.request = started, outcome
	if info.VerifiedModel != "" {
		s.recordWorkerUsageLocked(run, worker.UsageUpdate{
			RequestedModel: started.ModelSettings.Model, EffectiveModel: info.VerifiedModel,
			EffectiveEffort: info.EffectiveEffort, VerifiedModel: info.VerifiedModel,
		})
	}
	if access, ok := session.(worker.AccessSession); ok {
		run.setOpenCodeAccess(info.Provider, info.Model, access.Access(), s.providerQuotaPath)
		s.refreshCopilotQuota(run)
	}

	close(run.startupDone)
	return nil
}

func (s *Service) finishStartupFailure(run *workerRun, provisioned Worker, request *requestRun, cause, rollbackErr error, removal sessionDeletion) {
	var checkout RequestRevision
	if provisioned.ReviewOf != "" {
		checkout = s.reviewCheckout(request)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	s.removeWorkerLocked(run)
	failedWorker := run.worker
	removal.forget(&failedWorker)
	failedWorker.StartupPending, failedWorker.StartupFailed = false, true
	failedWorker.Worktree, failedWorker.WorktreeRemoved = provisioned.Worktree, provisioned.WorktreeRemoved

	switch {
	case request.isCanceled():
		failedWorker.Status, failedWorker.LatestActivity = canceled, "Start canceled"
		request.request.Status = canceled
		request.recordServiceCancel()
	case s.context.Err() != nil:
		failedWorker.Status, failedWorker.LatestActivity = interrupted, "Start interrupted"
		request.request.Status = interrupted
	default:
		failedWorker.Status, failedWorker.LatestActivity = failed, "Runtime startup failed"
		request.request.Status = failed
		request.request.Error = cause.Error()
	}

	request.request.FinishedAt = time.Now()
	s.failedStarts[failedWorker.ID] = failedWorker
	// A close that waits for this start reads what became of the worktree here.
	run.worker = failedWorker
	if rollbackErr != nil {
		appendStartupError(&request.request, fmt.Errorf("roll back assigned checkout: %w", rollbackErr))
	}
	if failedWorker.ReviewOf != "" {
		request.recordReviewerOutcome(failedWorker)
	}
	if err := s.persist(failedWorker, request.request); err != nil {
		log.Printf("record failed start for worker %s: %v", failedWorker.ID, err)
		appendStartupError(&request.request, fmt.Errorf("record failed start: %w", err))
	}

	request.cancel()
	close(run.startupDone)
	if failedWorker.ReviewOf != "" {
		s.finishReviewLocked(request, checkout)
	} else {
		s.stopCorrectionLocked(s.activeCorrectionLocked(request.request), request.request.Status)
	}
	s.finishRequestLocked(request)
}

func appendStartupError(request *Request, err error) {
	if request.Error == "" {
		request.Error = err.Error()
		return
	}

	request.Error += "\n" + err.Error()
}
