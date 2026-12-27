package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// RestartInput names a running request and the model its new worker runs on.
type RestartInput struct {
	RequestID string  `json:"request_id" jsonschema:"ID of the working or stalled request to restart"`
	Model     string  `json:"model,omitempty" jsonschema:"Prefer a Codex family such as astra for its newest catalog version, or give a full ID to pin a version. An effort without a model keeps the worker's model"`
	Effort    *string `json:"effort,omitempty" jsonschema:"Reasoning effort of the new worker; without model the model stays"`
	Runtime   Runtime `json:"runtime,omitempty" jsonschema:"Runtime of the new worker: codex, opencode, claude-code or copilot; defaults to the worker's runtime"`
}

// RestartLink names the worker and request a restart started.
type RestartLink struct {
	WorkerID  string `json:"worker_id"`
	RequestID string `json:"request_id"`
}

const restartedReasonPrefix = "restarted as "

func (link RestartLink) closeReason() string {
	return restartedReasonPrefix + link.WorkerID + "/" + link.RequestID
}

// RestartResult is what a restart answers.
type RestartResult struct {
	// CanceledWorkerID and CanceledRequestID name the restarted request. It
	// ends canceled with restarted_as naming the new one.
	CanceledWorkerID  string `json:"canceled_worker_id"`
	CanceledRequestID string `json:"canceled_request_id"`
	// CanceledQueuedRequestIDs are the follow-ups queued on the old worker,
	// which the restart canceled as cancel does.
	CanceledQueuedRequestIDs []string `json:"canceled_queued_request_ids,omitempty"`
	// WorkerID and RequestID name the new worker and its request; both are
	// empty when the new worker could not start.
	WorkerID  string  `json:"worker_id,omitempty"`
	RequestID string  `json:"request_id,omitempty"`
	Runtime   Runtime `json:"runtime,omitempty"`
	Model     string  `json:"model,omitempty"`
	// WIPCommit and WIPMessage are as in CancelResult.
	WIPCommit  string `json:"wip_commit,omitempty"`
	WIPMessage string `json:"wip_message,omitempty"`
	Message    string `json:"message"`
}

// ErrRestartRefused marks a restart the service does not make. Its message
// names the reason. Nothing changed.
var ErrRestartRefused = errors.New("restart refused")

// restartAction is the cancel action of a request a restart stopped.
const restartAction = "restart"

// requestRestart records a restart of a running request with another model.
// While pending, waits treat the canceled request as still running, so they
// see restarted_as once it is known.
type requestRestart struct {
	pending bool
}

// restartPending reports that a restart of the request is still handing it
// over.
func (r *requestRun) restartPending() bool {
	return r.restart != nil && r.restart.pending
}

// restarter says who restarts and what it may restart.
type restarter struct {
	source  CancelSource
	private bool
	actor   Sender
}

// RestartRequest restarts a running request for the user in the TUI, who may
// restart any worker. The canceled request stays undelivered, so the owner's
// wait --any returns it once, with restarted_as.
func (s *Service) RestartRequest(ctx context.Context, input RestartInput) (RestartResult, error) {
	return s.restartRequest(ctx, input, restarter{source: CancelSource{Source: CancelFromTUI, Action: restartAction}, actor: User})
}

// RestartOwnedRequest restarts a running request for the coordinating agent
// that owns its worker, as CancelOwnedWorker allows.
func (s *Service) RestartOwnedRequest(ctx context.Context, input RestartInput, owner WorkerOwner) (RestartResult, error) {
	owner = owner.normalized()
	return s.restartRequest(ctx, input, restarter{
		source: CancelSource{Source: CancelFromCoordinator, Action: restartAction, OwnerID: owner.OwnerID, OwnerLabel: owner.OwnerLabel},
		actor:  Coordinator,
	})
}

// RestartSessionRequest restarts a running request for the coordinating
// agent of a private session, whose service holds only its own workers.
func (s *Service) RestartSessionRequest(ctx context.Context, input RestartInput) (RestartResult, error) {
	return s.restartRequest(ctx, input, restarter{source: CancelSource{Source: CancelFromCoordinator, Action: restartAction}, private: true, actor: Coordinator})
}

// restartRequest cancels a running request and hands its worktree and branch,
// with the partial changes, to a new worker on the given model. Every check
// runs before anything changes; then: cancel, wait for the runtime to stop
// and the WIP commit, hand over the worktree, start the new worker, and only
// then close the old one.
func (s *Service) restartRequest(_ context.Context, input RestartInput, by restarter) (RestartResult, error) {
	start, err := s.restartStart(input, by)
	if err != nil {
		return RestartResult{}, err
	}
	// Check the runtime settings before canceling the running request.
	launch, err := s.resolveWorkerStart(askedStart(start.Options()))
	if err == nil {
		err = s.checkStartRuntime(s.context, launch, start.Repository)
	}
	if err == nil {
		err = s.resolveLaunchModels(s.context, &launch)
	}
	if err == nil {
		err = s.validateReviewModel(s.context, launch.Reviewer)
	}
	if err == nil {
		settings := worker.ModelSettings{Model: start.Model}
		if start.Effort != nil {
			settings.Effort = *start.Effort
		}
		err = s.checkRestartCatalog(s.context, start.Runtime, settings)
	}
	if err != nil {
		return RestartResult{}, fmt.Errorf("%w: %w; the request keeps running", ErrRestartRefused, err)
	}
	start.Model, start.Reviewer = launch.Model, launch.Reviewer

	s.mu.Lock()
	old, request, err := s.restartTargetLocked(input.RequestID, by)
	if err != nil {
		s.mu.Unlock()
		return RestartResult{}, err
	}
	// The checks ran without the lock, so the task, the worker's owner,
	// name and run label may have changed during them: a message the
	// runtime confirmed meanwhile, an owner the worker took and a rename
	// must still reach the successor. Everything else of the start, the
	// resolved model and reviewer included, is as the checks saw it.
	start.Task = s.restartTaskLocked(request)
	start.WorkerOwner = old.worker.WorkerOwner
	start.Name, start.RunLabel = old.worker.Name, old.worker.RunLabel
	request.restart = &requestRestart{pending: true}
	// Until the hand-over ends the old worker takes no follow-up and cannot be
	// closed, so nothing runs in the worktree the new worker adopts.
	old.restarting = request
	// As cancel: the correction loop stops, the active request is canceled
	// with a WIP commit, and queued follow-ups are canceled too.
	cancelResult, err := s.cancelLocked(old, by.source, old.worker.savesWIP())
	result := RestartResult{CanceledWorkerID: old.worker.ID, CanceledRequestID: request.request.RequestID}
	s.mu.Unlock()
	for _, id := range cancelResult.RequestIDs {
		if id != result.CanceledRequestID {
			result.CanceledQueuedRequestIDs = append(result.CanceledQueuedRequestIDs, id)
		}
	}
	if err != nil {
		s.endRestart(old, request)
		return RestartResult{}, err
	}

	select {
	case <-request.done:
	case <-s.context.Done():
		s.endRestart(old, request)
		return result, s.context.Err()
	}

	s.mu.Lock()
	result.WIPCommit, result.WIPMessage = request.request.WIPCommit, request.request.WIPMessage
	snapshot := old.worker
	// The turn's end waits for the messages sent now (awaitSendNow), so a
	// message the runtime confirmed before the request stopped is recorded
	// by now, and its confirmation may also have given the worker an owner;
	// a rename may have come in as well. Take the task, the owner, the name
	// and the run label again, as the request leaves them.
	start.Task = s.restartTaskLocked(request)
	start.WorkerOwner = snapshot.WorkerOwner
	start.Name, start.RunLabel = snapshot.Name, snapshot.RunLabel
	s.mu.Unlock()

	if snapshot.Role == writing && snapshot.Worktree != nil && !snapshot.WorktreeRemoved {
		start.adopt = &adoptedWorktree{tree: *snapshot.Worktree, from: snapshot.ID}
		start.Task += restartNote(snapshot, result)
	}
	var receipt Receipt
	if err = s.endForHandover(old); err == nil {
		receipt, err = s.Start(start)
	}
	if err == nil {
		// Once the request is canceled the hand-over completes, also when
		// the caller disconnects, so the restart is always recorded.
		err = s.awaitRestartedStart(receipt)
	}
	if err != nil {
		s.endRestart(old, request)
		result.Message = fmt.Sprintf("the request %s is canceled, but the new worker did not start: %v. "+
			"The old worker %s keeps its worktree and branch", result.CanceledRequestID, err, snapshot.ID)
		if result.WIPCommit != "" {
			result.Message += " with WIP commit " + shortCommit(result.WIPCommit)
		}
		return result, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	result.WorkerID, result.RequestID, result.Runtime, result.Model = receipt.WorkerID, receipt.RequestID, receipt.Runtime, receipt.Model
	result.Message = s.finishRestartLocked(old, request, receipt, by)
	return result, nil
}

// restartStart builds the new worker's start from the running request, under
// the lock, without changing anything.
func (s *Service) restartStart(input RestartInput, by restarter) (StartInput, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	run, request, err := s.restartTargetLocked(input.RequestID, by)
	if err != nil {
		return StartInput{}, err
	}

	w := run.worker
	task := s.restartTaskLocked(request)
	reviewer := request.request.Reviewer
	if root := s.requests[request.request.CorrectionRootID]; root != nil {
		reviewer = root.request.Reviewer
	}
	start, err := w.startSettings().restartInput(input, reviewer)
	if err != nil {
		return StartInput{}, err
	}
	start.Name, start.Kind, start.RunLabel = w.Name, w.Kind, w.RunLabel
	start.Repository, start.Task = w.Repository, task
	start.WorkerOwner, start.restartOf = w.WorkerOwner, request.request.RequestID
	start.RunBudget = w.RunBudget
	if err := s.checkStartApprovals(start.Runtime, start.Role, start.AskApprovals); err != nil {
		return StartInput{}, fmt.Errorf("%w: %w; the request keeps running", ErrRestartRefused, err)
	}
	if err := s.checkWorktreeHandover(w, start.Runtime); err != nil {
		return StartInput{}, fmt.Errorf("%w: %w; the request keeps running", ErrRestartRefused, err)
	}
	return start, nil
}

// restartTaskLocked is the task the successor continues: the request's own
// task, or that of the correction it was fixing, each with the messages sent
// now into it. The restart reads it again under the lock it cancels in, so a
// message the runtime confirmed while the checks ran is not left out.
func (s *Service) restartTaskLocked(request *requestRun) string {
	task := request.request.Task
	if rootID := request.request.CorrectionRootID; rootID != "" {
		if root := s.requests[rootID]; root != nil {
			task = root.request.Task + sentNowNotes(root.request, restartedSentNowHeading) +
				"\n\nThe canceled run was in a correction round. It was fixing these findings:\n\n" + request.request.Task
		}
	}
	return task + sentNowNotes(request.request, restartedSentNowHeading)
}

// restartTargetLocked finds the request to restart and refuses one that a
// restart may not stop.
func (s *Service) restartTargetLocked(requestID string, by restarter) (*workerRun, *requestRun, error) {
	request, exists := s.requests[requestID]
	if !exists {
		return nil, nil, ErrRequestNotFound
	}
	refuse := func(reason string) (*workerRun, *requestRun, error) {
		return nil, nil, fmt.Errorf("%w: %s", ErrRestartRefused, reason)
	}
	if link := request.request.RestartedAs; link != nil {
		return refuse("already restarted as " + link.WorkerID + "/" + link.RequestID)
	}
	if request.restart != nil {
		return refuse("a restart of this request is already running")
	}
	run, err := s.workerLocked(request.request.WorkerID)
	if err != nil {
		return refuse("its worker is closed; use a follow-up on a new worker")
	}
	caller := workerCaller{ownerID: by.source.OwnerID, allWorkers: by.actor == User || by.private}
	if reason := caller.refusal(run.worker.OwnerID, restartWorkerAction); reason != "" {
		return refuse(reason)
	}
	switch {
	case run.worker.ReviewOf != "":
		return refuse("reviewers and verifiers of a review panel cannot be restarted")
	case request.request.Review != nil && request.request.Review.Status == reviewPending:
		return refuse("the review is running; wait for it or cancel it")
	case request.request.Status == failed:
		return refuse("the request failed; retry it in the TUI or send a follow-up")
	case request.request.finished():
		return refuse("the request finished meanwhile; use a follow-up")
	case run.active != request:
		return refuse("the request has not started yet; cancel it instead")
	case request.isCanceled():
		return refuse("the request is being canceled")
	case run.worker.Closed:
		return refuse("its worker is closing")
	}

	return run, request, nil
}

// restartNote tells the new worker where the canceled run left off.
func restartNote(old Worker, result RestartResult) string {
	note := "\n\nThis task was restarted with another model. The previous worker's run was canceled; " +
		"its partial work is in this worktree on branch " + old.Worktree.Branch + ". Continue it, do not redo it."
	switch {
	case result.WIPCommit != "" && result.WIPMessage != "":
		note += " Its uncommitted changes were saved as the WIP commit " + shortCommit(result.WIPCommit) +
			" at the tip of the branch, but the Git broker could not record it, so it cannot be dissolved: " +
			"leave it in place, finish the work and commit on top of it with a proper message in your commit message convention."
	case result.WIPCommit != "":
		note += " Its uncommitted changes were saved as the WIP commit " + shortCommit(result.WIPCommit) +
			" at the tip of the branch. Dissolve it once with git reset --soft HEAD~1, as a command of its own: it drops the commit and keeps the changes staged. " +
			"Then finish the work and commit everything with a proper message in your commit message convention, " +
			"so that no WIP commit is left on the branch. The Git broker runs that reset only while HEAD is this WIP commit."
	case result.WIPMessage != "":
		note += " Saving its changes: " + strings.TrimSuffix(strings.Join(strings.Fields(result.WIPMessage), " "), ".") +
			". Check git status and the branch's commits first."
	default:
		note += " No WIP commit was made, so any changes it left are uncommitted in this worktree; check git status and the branch's commits first."
	}
	return note
}

// adoptedWorktree is the worktree a restart hands from one worker to the next.
type adoptedWorktree struct {
	tree Worktree
	from string
}

// adoptWorktree makes the new worker the owner of the handed-over worktree.
func adoptWorktree(tree Worktree, workerID string) error {
	return os.WriteFile(filepath.Join(tree.GitDir, worktreeOwnerFile), []byte(workerID), 0600)
}

// awaitRestartedStart waits until the new worker started or failed to.
func (s *Service) awaitRestartedStart(receipt Receipt) error {
	s.mu.Lock()
	run, err := s.workerLocked(receipt.WorkerID)
	s.mu.Unlock()
	if err != nil {
		return s.failedStartError(receipt)
	}

	select {
	case <-run.startupDone:
	case <-s.context.Done():
		return s.context.Err()
	}
	return s.failedStartError(receipt)
}

func (s *Service) failedStartError(receipt Receipt) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, failed := s.failedStarts[receipt.WorkerID]; !failed {
		return nil
	}
	message := "the new worker's runtime did not start"
	if request := s.requests[receipt.RequestID]; request != nil && request.request.Error != "" {
		message, _, _ = strings.Cut(request.request.Error, "\n")
	}
	return errors.New(message)
}

// endRestart ends a restart that did not hand the request over: waits see
// the canceled request as finished, and the old worker takes work again.
func (s *Service) endRestart(old *workerRun, request *requestRun) {
	s.mu.Lock()
	defer s.mu.Unlock()
	request.restart = nil
	if old.restarting == request {
		old.restarting = nil
	}
	s.notifyDeliveryLocked()
}

// finishRestartLocked links the two requests, takes the worktree from the old
// worker and closes it. Closing never removes the handed-over worktree.
func (s *Service) finishRestartLocked(old *workerRun, request *requestRun, receipt Receipt, by restarter) string {
	link := &RestartLink{WorkerID: receipt.WorkerID, RequestID: receipt.RequestID}
	request.request.RestartedAs = link
	request.restart.pending = false
	old.restarting = nil
	// Ownership has already moved to the new worker. A failed checkpoint
	// must never let the old worker use or remove that checkout again.
	worker := &old.worker
	if worker.Role == writing && worker.Worktree != nil {
		worker.WorktreeHandedTo = receipt.WorkerID
		worker.Worktree = nil
	}
	var problems []string
	if err := s.writeRecord(*worker, request.request); err != nil {
		problems = append(problems, "record the restart: "+err.Error())
	}

	reason := link.closeReason()
	actor := by.actor
	if _, err := s.closeWorkerLocked(old, closer{actor: actor, reason: reason, ownerID: by.source.OwnerID}); err != nil {
		problems = append(problems, "close the old worker: "+err.Error())
		// The successor already owns the checkout. Even a failed closure
		// checkpoint must stop the old loop and refuse new submissions.
		if s.closeRecoveredWorker(worker) {
			worker.ClosedBy, worker.CloseReason = actor, reason
			select {
			case old.wake <- struct{}{}:
			default:
			}
		}
	}
	s.notifyDeliveryLocked()

	message := fmt.Sprintf("Restarted %s as worker %s, request %s; the old worker is %s", request.request.RequestID, receipt.WorkerID, receipt.RequestID, archiveHint)
	if worker.WorktreeHandedTo != "" {
		message += "; the new worker continues in the same worktree"
		if request.request.WIPCommit != "" {
			message += " from WIP commit " + shortCommit(request.request.WIPCommit)
		}
		message += ". If the provider rejects the model at the first prompt, the new request fails and the worktree stays with the new worker"
	}
	if len(problems) != 0 {
		message += ". Problems: " + strings.Join(problems, "; ")
	}
	return message
}
