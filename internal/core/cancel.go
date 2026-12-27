package core

import (
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// CancelOptions say what a cancel does with the worker's partial changes.
type CancelOptions struct {
	// NoWIP leaves a writer's remaining changes uncommitted in its worktree.
	// Without it, the changes become one WIP commit once the runtime stopped.
	NoWIP bool `json:"no_wip,omitempty" jsonschema:"Leave the writer's partial changes uncommitted in its worktree instead of saving them as a WIP commit"`
}

type CancelResult struct {
	WorkerID   string   `json:"worker_id"`
	RequestIDs []string `json:"canceled_request_ids"`
	// Requests names each of those requests with its kind, the request it
	// belongs to and who started it, in the same order.
	Requests []CanceledRequest `json:"canceled_requests"`
	// StoppedCorrection names the correction chain the cancel stopped.
	StoppedCorrection *StoppedCorrection `json:"stopped_correction,omitempty"`
	// WIPCommit is the WIP commit that saved the writer's partial changes.
	// WIPMessage says why there is none when the changes could not be
	// committed, or that the commit is still to come.
	WIPCommit  string `json:"wip_commit,omitempty"`
	WIPMessage string `json:"wip_message,omitempty"`
}

// cancelWIPWait bounds how long a cancel waits for the runtime to stop so
// that its answer can name the WIP commit. A slower runtime gets its WIP
// commit later; the request's status names it then.
var cancelWIPWait = 20 * time.Second

const (
	canceling = "canceling"
	canceled  = "canceled"
)

// Cancel stops a worker's work at the user's request in the TUI. The user may
// cancel any worker.
func (s *Service) Cancel(workerID string, options CancelOptions) (CancelResult, error) {
	return s.cancel(workerID, CancelSource{Source: CancelFromTUI, Action: cancelAction}, options, workerCaller{allWorkers: true})
}

// CancelOwnedWorker stops a worker's work for a coordinating agent of the
// shared service. It refuses a worker that another conversation owns, also
// to a caller without a conversation; an unowned worker, such as one an
// older CLI started, is anyone's to cancel.
func (s *Service) CancelOwnedWorker(workerID string, owner WorkerOwner, options CancelOptions) (CancelResult, error) {
	owner = owner.normalized()
	source := CancelSource{Source: CancelFromCoordinator, Action: cancelAction, OwnerID: owner.OwnerID, OwnerLabel: owner.OwnerLabel}
	return s.cancel(workerID, source, options, workerCaller{ownerID: owner.OwnerID})
}

// CancelSessionWorker stops a worker's work for the coordinating agent of a
// private session, whose service holds only its own workers.
func (s *Service) CancelSessionWorker(workerID string, options CancelOptions) (CancelResult, error) {
	return s.cancel(workerID, CancelSource{Source: CancelFromCoordinator, Action: cancelAction}, options, workerCaller{allWorkers: true})
}

func (s *Service) cancel(workerID string, source CancelSource, options CancelOptions, caller workerCaller) (CancelResult, error) {
	s.mu.Lock()
	var result CancelResult
	var err error
	var active *requestRun
	found := false
	for _, run := range s.workers {
		if run.worker.ID != workerID {
			continue
		}
		found = true
		// The check shares the lock with the cancel.
		if reason := caller.refusal(run.worker.OwnerID, cancelWorkerAction); reason != "" {
			s.mu.Unlock()
			return CancelResult{}, fmt.Errorf("%w: %s", ErrWorkerCancelRefused, reason)
		}

		result, err = s.cancelLocked(run, source, !options.NoWIP && run.worker.savesWIP())
		if run.active != nil && run.active.wip {
			active = run.active
		}
		break
	}
	s.mu.Unlock()

	if !found {
		return CancelResult{}, ErrWorkerNotFound
	}
	if active != nil {
		s.addWIPOutcome(&result, active)
	}
	return result, err
}

// addWIPOutcome waits for the canceled request to finish, which happens after
// the runtime stopped and the WIP commit was tried, and names the outcome.
func (s *Service) addWIPOutcome(result *CancelResult, request *requestRun) {
	timer := time.NewTimer(cancelWIPWait)
	defer timer.Stop()
	select {
	case <-request.done:
	case <-timer.C:
		result.WIPMessage = "the runtime is still stopping or the commit is still running; the partial changes become a WIP commit, and the request's status names it"
		return
	case <-s.context.Done():
		result.WIPMessage = "the service stopped before the WIP commit; the changes are uncommitted in the worktree"
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	result.WIPCommit, result.WIPMessage = request.request.WIPCommit, request.request.WIPMessage
}

// cancelLocked stops the worker's work. saveWIP asks for the active request's
// partial changes to be committed once its runtime stopped (saveWIP in wip.go).
func (s *Service) cancelLocked(run *workerRun, source CancelSource, saveWIP bool) (CancelResult, error) {
	result := CancelResult{WorkerID: run.worker.ID, RequestIDs: []string{}, Requests: []CanceledRequest{}}
	var persistenceError error
	if latest := s.requests[run.worker.LatestRequestID]; latest != nil && !latest.request.Review.verifies(latest.request.RequestID) {
		if root := s.activeCorrectionLocked(latest.request); root != nil {
			persistenceError = s.stopCorrectionLocked(root, canceled)
			result.StoppedCorrection = &StoppedCorrection{
				RootRequestID: root.request.RequestID, Round: root.request.Correction.Round, RootStatus: root.request.Status,
			}
		}
	}

	if request := run.active; request != nil {
		if !request.isCanceled() {
			// The first cancel decides; a later one does not change it.
			request.wip = saveWIP
		}
		persistenceError = errors.Join(persistenceError, s.cancelActiveLocked(run, source))
		result.RequestIDs = append(result.RequestIDs, request.request.RequestID)
		result.Requests = append(result.Requests, s.canceledRequestLocked(request.request))
	}

	for len(run.queue) > 0 {
		request := run.queue[0]
		end := run.ending(request, canceled, &source)
		if err := s.finishRequestLocked(run, request, end, nil); err != nil {
			persistenceError = errors.Join(persistenceError, fmt.Errorf("record canceled request %s: %w", request.request.RequestID, err))
		}
		result.RequestIDs = append(result.RequestIDs, request.request.RequestID)
		result.Requests = append(result.Requests, s.canceledRequestLocked(request.request))
	}

	return result, persistenceError
}

// cancelActiveLocked stops the active request and records who stopped it
// before the runtime has stopped, so a restart in between keeps the source.
func (s *Service) cancelActiveLocked(run *workerRun, source CancelSource) error {
	request := run.active
	if request.isCanceled() {
		return nil
	}
	request.stalledAtCancel = request.stalled
	log.Printf("request %s (worker %s) canceled by %s, stalled: %t", request.request.RequestID, run.worker.ID, source.Source, request.stalled)
	request.cancel()
	request.request.Status = canceling
	for id, approval := range s.pendingApprovals {
		if approval.request == request {
			s.finishApproval(id, approval, canceled)
		}
	}
	s.expireQuestionsLocked(request)
	run.worker.Status = canceling
	run.worker.LatestActivity = "Stopping request"
	request.recordCancel(source)
	if err := s.checkpoint(&request.request); err != nil {
		return fmt.Errorf("record canceled request %s: %w", request.request.RequestID, err)
	}
	return nil
}

func (s *Service) finishTurn(run *workerRun, request *requestRun, session worker.Session, reply string, err error) bool {
	if session.Reusable() && !request.isCanceled() {
		// A failed request saves its partial changes before the finish
		// reads the worktree, as a cancel does.
		s.saveFailedWIP(run, request, err)
		revision := s.captureFinish(run, request, err)
		if revision.interrupted {
			s.leaveInterrupted(run, request)
			return true
		}
		if s.completeWithEvidence(run, request, reply, err, revision, session) {
			return true
		}
	}

	// Keep this request active until the runtime has stopped background work.
	var cleanupError error
	if request.isCanceled() {
		if request.stalledAtCancel {
			// A stalled session may hold calls without output and carry
			// the fault into the follow-up, which starts fresh instead.
			session.Close()
		}
		cleanupError = session.StopBackgroundTerminals()
	}
	reusable := session.Reusable()
	if !reusable {
		session.Close()
		if request.isCanceled() {
			s.afterSessionEndedByCancel(run, request, session)
		} else if restoresAfterStop(session) {
			s.mu.Lock()
			run.resumeStoredSession = true
			s.mu.Unlock()
		}
	}

	// The end of a session can leave what its last look did not see yet.
	s.mu.Lock()
	blocked := request.wipBlocked != ""
	s.mu.Unlock()
	if !reusable && !blocked {
		if held := s.settleWorktree(s.context, run, request); held != nil {
			s.blockWIP(request, heldWorktreeReason)
			err = errors.Join(err, held)
		}
	}

	// A session that ends the worker's processes itself has done that
	// already (runWorkerRequest blocks the WIP when it could not confirm it),
	// and the real Codex often leaves this cleanup call unanswered for the
	// control timeout. Only a session without that guarantee depends on it.
	if _, endsProcesses := session.(worker.ProcessEnder); cleanupError != nil && !endsProcesses {
		s.blockWIP(request, "Better Orchestrator could not confirm that every background terminal of the worker ended")
	}
	// The runtime has stopped and its background work is gone, so the
	// worktree no longer changes.
	s.saveCanceledWIP(run, request)
	s.saveFailedWIP(run, request, err)
	revision := s.captureFinish(run, request, err)
	if cleanupError != nil {
		warning := fmt.Errorf("unable to confirm termination of worker background terminals: %w", cleanupError)
		if err == nil {
			s.mu.Lock()
			request.request.Error = warning.Error()
			s.mu.Unlock()
		} else {
			err = errors.Join(err, warning)
		}
	}
	s.completeWithEvidence(run, request, reply, err, revision, nil)
	return reusable
}

// afterSessionEndedByCancel decides how the worker's next session opens once
// a cancel ended the session, which is closed by now. A runtime that ended
// it itself turns interrupt & send off for the worker, and the next request
// opens a new session as before. When the service ended the process (the
// runtime did not answer the cancel in time, or its input was blocked), a
// read-only worker resumes its stored session; a writer's private profile
// went with its process, so it gets a new session with excerpts, unless the
// session says that it can be restored (worker.StopRestorer), as does every
// worker after a cancel of a stalled request.
func (s *Service) afterSessionEndedByCancel(run *workerRun, request *requestRun, session worker.Session) {
	var ended string
	if observer, ok := session.(worker.StopObserver); ok {
		ended = observer.StopEndedSession()
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	reason := ended
	if reason == "" {
		reason = "the runtime did not confirm the stop in time, so Better Orchestrator ended its process"
	}
	if request.stalledAtCancel {
		reason = stalledSessionEnds
	}
	defer s.noteInterruptContextLossLocked(run, request, reason)
	switch {
	case ended != "":
		run.stopEndedSession = ended
		log.Printf("worker %s: %s; interrupt & send is off for it", run.worker.ID, ended)
	case !request.stalledAtCancel && (run.worker.Role != writing || restoresAfterStop(session)):
		run.resumeStoredSession = true
	default:
		// Only a runtime that can restore a session after a cancel says which
		// one is worth it.
		if _, ok := session.(worker.StopRestorer); !ok {
			return
		}
		pending := run.worker
		pending.startsFreshSession = true
		if err := s.saveWorker(run, pending); err != nil {
			log.Printf("worker %s: record that its session was given up: %v", run.worker.ID, err)
			run.worker.startsFreshSession = true
		}
	}
}

func (r *requestRun) isCanceled() bool {
	return r.cancelContext.Err() != nil
}
