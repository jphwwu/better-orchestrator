package core

import (
	"context"
	"errors"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// wipOutcome is what saveWIP did: the commit that holds the partial changes,
// or the reason there is none. Both are empty when the worktree had no
// changes or the worker is not to commit.
type wipOutcome struct {
	Commit  string
	Message string
}

// wipReason is why a WIP commit was made, as its subject names it.
type wipReason string

// uncertainWIPMessage, like unnamedWIPMessage, leaves open which of the
// branch's commits are the worker's (captureRequestWorktreeOutcome).
const uncertainWIPMessage = "the WIP commit was stopped, and the branch has a new commit that is not certainly the WIP commit; " +
	"check git log and git status in the worktree"

const unnamedWIPMessage = "the WIP commit was made, but Git could not name it; it is the tip of the worker's branch"

const (
	wipCanceled  wipReason = "canceled"
	wipFailed    wipReason = "failed"
	wipRestarted wipReason = "restarted"
)

// savesWIP reports whether a stopped or failed worker's partial changes
// become a WIP commit: a writer that may commit, with its worktree still
// there. A writer started with commit: never keeps them uncommitted.
func (w Worker) savesWIP() bool {
	return w.Role == writing && !w.Commit.NoCommit() && w.Worktree != nil && !w.WorktreeRemoved && w.ReviewOf == ""
}

// wipSubject is the message of the WIP commit. The name is one line, and the
// reason says why the commit was made.
func (w Worker) wipSubject(why wipReason) string {
	return "WIP: " + strings.Join(strings.Fields(w.DisplayName()), " ") + " (" + string(why) + ")"
}

// saveWIP commits everything a worker changed in its worktree, tracked and
// untracked but not ignored, as one commit on its branch through the Git
// broker, which records it for the request requestID. The caller has stopped
// the runtime first, so nothing writes to the worktree meanwhile. It is the one WIP step: a cancel, a restart and a failed
// request call it.
//
// It never loses work and never commits what must not be committed. It
// commits nothing for a worker that must not commit, with a merge,
// cherry-pick, revert, rebase or bisect in progress (a commit would finish or
// confuse it, so the answer says it was left in progress), or without
// changes. When Git fails, the worktree stays as it
// was and the outcome says why.
func (s *Service) saveWIP(ctx context.Context, w Worker, requestID string, why wipReason) wipOutcome {
	if !w.savesWIP() {
		return wipOutcome{}
	}

	tree := w.Worktree
	metadata, err := sandbox.WorktreeMetadata(tree.Path, tree.CommonDir, tree.GitDir, tree.Branch)
	if err != nil {
		return wipFailure(err)
	}
	metadata.WIPRequest = requestID

	commit, err := sandbox.CommitWIP(ctx, tree.Path, metadata, w.wipSubject(why))
	var refused *sandbox.CommitRefusedError
	var inProgress *sandbox.InProgressError
	switch {
	case errors.As(err, &inProgress):
		return wipOutcome{Message: "a " + inProgress.Operation + " was left in progress, so the changes stay uncommitted in the worktree; " +
			"finish or abort it there"}
	case errors.As(err, &refused):
		return wipOutcome{}
	case errors.Is(err, sandbox.ErrWIPCommitUnrecorded):
		return wipOutcome{Commit: commit, Message: err.Error()}
	case errors.Is(err, sandbox.ErrWIPUncertain):
		return wipOutcome{Message: uncertainWIPMessage}
	case errors.Is(err, sandbox.ErrWIPTimeout), errors.Is(err, sandbox.ErrWIPInterrupted):
		return wipOutcome{Message: err.Error() + "; the changes stay uncommitted in the worktree"}
	case err != nil:
		return wipFailure(err)
	}

	return wipOutcome{Commit: commit}
}

func wipFailure(err error) wipOutcome {
	reason := strings.Join(strings.Fields(err.Error()), " ")
	return wipOutcome{Message: "no WIP commit was made: " + reason + "; the changes stay uncommitted in the worktree"}
}

// saveCanceledWIP records the WIP commit of a request that was canceled with
// one asked for. The runtime has stopped; the request still holds the worker,
// so no other request starts in the worktree meanwhile.
func (s *Service) saveCanceledWIP(run *workerRun, request *requestRun) {
	s.mu.Lock()
	if !request.wip || request.wipDone || !request.isCanceled() {
		s.mu.Unlock()
		return
	}
	request.wipDone = true
	why := wipCanceled
	if source := request.request.CanceledBy; source != nil && source.Action == restartAction {
		why = wipRestarted
	}
	s.mu.Unlock()

	s.recordWIP(run, request, why)
}

// saveFailedWIP records the WIP commit of a request that failed, whatever
// failed it: a denied operation, a provider error, a rejected model. It is
// the cancel's rule for a request nobody canceled: a writer that may commit
// saves its partial changes, and without changes there is no commit. The
// runtime has ended its processes, as for a cancel; when that could not be
// confirmed, blockWIP says so and nothing is committed.
func (s *Service) saveFailedWIP(run *workerRun, request *requestRun, runError error) {
	if !requestFailed(runError) {
		return
	}

	s.mu.Lock()
	if request.wipDone || request.isCanceled() || !run.worker.savesWIP() {
		s.mu.Unlock()
		return
	}
	request.wipDone = true
	s.mu.Unlock()

	s.recordWIP(run, request, wipFailed)
}

// recordWIP makes the request's WIP commit, or records why there is none.
func (s *Service) recordWIP(run *workerRun, request *requestRun, why wipReason) {
	s.mu.Lock()
	blocked := request.wipBlocked
	snapshot := run.worker
	requestID := request.request.RequestID
	s.mu.Unlock()

	var outcome wipOutcome
	if blocked != "" {
		outcome = wipOutcome{Message: "no WIP commit was made: " + blocked + "; the changes stay uncommitted in the worktree"}
	} else {
		outcome = s.saveWIP(s.context, snapshot, requestID, why)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	request.request.WIPCommit, request.request.WIPMessage = outcome.Commit, outcome.Message
}

// blockWIP records why the request's partial changes must not be committed.
func (s *Service) blockWIP(request *requestRun, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	request.wipBlocked = reason
}
