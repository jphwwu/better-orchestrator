package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// RestartInput names a running request and the model its new worker runs on.
type RestartInput struct {
	RequestID string  `json:"request_id" jsonschema:"ID of the working or stalled request to restart"`
	Model     string  `json:"model,omitempty" jsonschema:"Prefer a Codex family such as astra for its newest catalog version, or give a full ID to pin a version. An effort without a model keeps the worker's model"`
	Effort    *string `json:"effort,omitempty" jsonschema:"Reasoning effort of the new worker; without model the model stays"`
	Runtime   Runtime `json:"runtime,omitempty" jsonschema:"Runtime of the new worker: codex, opencode or claude-code; defaults to the worker's runtime"`
}

// RestartLink names the worker and request a restart started.
type RestartLink struct {
	WorkerID  string `json:"worker_id"`
	RequestID string `json:"request_id"`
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
	source CancelSource
	// refusal returns why the caller may not restart the worker, or "".
	refusal func(*workerRun) string
	// deliver marks the canceled request delivered for the caller.
	deliver bool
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
		refusal: func(run *workerRun) string {
			switch {
			case run.worker.OwnerID == "" || run.worker.OwnerID == owner.OwnerID:
				return ""
			case owner.OwnerID == "":
				return "worker belongs to a conversation; restart it from that conversation or in the TUI"
			default:
				return "worker belongs to another conversation"
			}
		},
		deliver: true, actor: Coordinator,
	})
}

// RestartSessionRequest restarts a running request for the coordinating
// agent of a private session, whose service holds only its own workers.
func (s *Service) RestartSessionRequest(ctx context.Context, input RestartInput) (RestartResult, error) {
	return s.restartRequest(ctx, input, restarter{source: CancelSource{Source: CancelFromCoordinator, Action: restartAction}, deliver: true, actor: Coordinator})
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
	// The same checks a start runs, before the cancel: a refused model or a
	// runtime that is not signed in leaves the request running.
	launch, err := s.previewWorkerStart(start.Options(), false)
	if err == nil {
		err = s.checkSignedIn(s.context, launch)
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
		err = s.checkCopilotCatalog(s.context, start.Runtime, settings)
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
	request.restart = &requestRestart{pending: true}
	// Until the hand-over ends the old worker takes no follow-up and cannot be
	// closed, so nothing runs in the worktree the new worker adopts.
	old.restarting = request
	// As cancel: the correction loop stops, the active request is canceled
	// with a WIP commit, and queued follow-ups are canceled too.
	cancelResult, err := s.cancelLocked(old, by.source, old.worker.savesWIP())
	s.mu.Unlock()
	result := RestartResult{CanceledWorkerID: old.worker.ID, CanceledRequestID: request.request.RequestID}
	for _, id := range cancelResult.RequestIDs {
		if id != request.request.RequestID {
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
	s.mu.Unlock()

	if snapshot.Role == writing && snapshot.Worktree != nil && !snapshot.WorktreeRemoved {
		start.adopt = &adoptedWorktree{tree: *snapshot.Worktree, from: snapshot.ID}
		start.Task += restartNote(snapshot, result)
	}
	receipt, err := s.Start(start)
	if err == nil {
		// Once the request is canceled the hand-over completes, also when
		// the caller disconnects, so the restart is always recorded.
		err = s.awaitRestartedStart(receipt)
	}
	if err != nil {
		s.endRestart(old, request)
		result.Message = fmt.Sprintf("the request %s is canceled, but the new worker did not start: %v. "+
			"The old worker %s keeps its worktree and branch", request.request.RequestID, err, snapshot.ID)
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
	envFile := w.EnvFile
	task := request.request.Task
	if rootID := request.request.CorrectionRootID; rootID != "" {
		if root := s.requests[rootID]; root != nil {
			task = root.request.Task + sentNowNotes(root.request, restartedSentNowHeading) +
				"\n\nThe canceled run was in a correction round. It was fixing these findings:\n\n" + request.request.Task
		}
	}
	task += sentNowNotes(request.request, restartedSentNowHeading)
	start := StartInput{
		Name: w.Name, Kind: w.Kind, RunLabel: w.RunLabel, Repository: w.Repository, Task: task,
		Runtime: w.Runtime.orDefault(), Model: w.Model, Role: w.Role, AskApprovals: w.AskApprovals,
		Commit: w.Commit, ReadPaths: slices.Clone(w.ReadPaths), GitHubRead: slices.Clone(w.GitHubRead), CheckCommands: slices.Clone(w.CheckCommands), Reviewer: request.request.Reviewer,
		EnvFile: &envFile, AllowLocalhost: slices.Clone(w.AllowLocalhost),
		NoReview: !request.request.Reviewer.requested(), StallAfterSeconds: w.StallAfterSeconds,
		WorkerOwner: w.WorkerOwner, restartOf: request.request.RequestID,
		profileName: w.Profile, commitConvention: w.CommitConvention,
	}
	if root := s.requests[request.request.CorrectionRootID]; root != nil {
		start.Reviewer = root.request.Reviewer
		start.NoReview = !start.Reviewer.requested()
	}
	if w.NoQuestions {
		noQuestions := true
		start.NoQuestions = &noQuestions
	}
	if w.SimulatorTests {
		simulatorTests := true
		start.SimulatorTests = &simulatorTests
	}
	if w.Effort != "" {
		effort := w.Effort
		start.Effort = &effort
	}
	if w.DiffBase != nil && w.DiffBase.Ref != "" {
		start.DiffBase = w.DiffBase.Ref
	}
	if w.Role != writing {
		start.Commit = ""
	}
	if input.Runtime != "" && input.Runtime.orDefault() != start.Runtime {
		// Another runtime knows other models and efforts.
		start.Runtime, start.Model, start.Effort = input.Runtime, "", nil
	}
	if input.Model != "" {
		start.Model = input.Model
	}
	if input.Effort != nil {
		effort := *input.Effort
		start.Effort = &effort
	}
	if input.Model == "" && input.Effort == nil && input.Runtime == "" {
		return StartInput{}, fmt.Errorf("%w: name a model, an effort or a runtime for the new worker", ErrRestartRefused)
	}

	return start, nil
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
	if by.refusal != nil {
		if reason := by.refusal(run); reason != "" {
			return refuse(reason)
		}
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
	worker := old.worker
	if worker.Role == writing && worker.Worktree != nil {
		worker.WorktreeHandedTo = receipt.WorkerID
		worker.Worktree = nil
	}
	var problems []string
	if err := s.persist(worker, request.request); err != nil {
		problems = append(problems, "record the restart: "+err.Error())
	}
	old.worker = worker

	reason := "restarted as " + receipt.WorkerID + "/" + receipt.RequestID
	actor := by.actor
	if _, err := s.closeWorkerLocked(old, closer{actor: actor, reason: reason, ownerID: by.source.OwnerID}); err != nil {
		problems = append(problems, "close the old worker: "+err.Error())
	}
	if by.deliver {
		if err := s.recordDeliveryLocked(old.worker, &request.request); err != nil {
			problems = append(problems, err.Error())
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
