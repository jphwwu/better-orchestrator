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

// savesWIP reports whether a canceled worker's partial changes become a WIP
// commit: a writer that may commit, with its worktree still there. A writer
// started with commit: never keeps them uncommitted.
func (w Worker) savesWIP() bool {
	return w.Role == writing && !w.Commit.NoCommit() && w.Worktree != nil && !w.WorktreeRemoved && w.ReviewOf == ""
}

// wipSubject is the message of the WIP commit. The name is one line.
func (w Worker) wipSubject() string {
	return "WIP: " + strings.Join(strings.Fields(w.DisplayName()), " ") + " (canceled)"
}

// saveWIP commits everything a worker changed in its worktree, tracked and
// untracked but not ignored, as one commit on its branch through the Git
// broker. The caller has stopped the runtime first, so nothing writes to the
// worktree meanwhile. It is the one WIP step: a cancel calls it today, and
// ticket 01's restart will.
//
// It never loses work and never commits what must not be committed. It
// commits nothing for a worker that must not commit, with a merge,
// cherry-pick, revert, rebase or bisect in progress (a commit would finish or
// confuse it, so the answer says it was left in progress), or without
// changes. When Git fails, the worktree stays as it
// was and the outcome says why.
func (s *Service) saveWIP(ctx context.Context, w Worker) wipOutcome {
	if !w.savesWIP() {
		return wipOutcome{}
	}

	tree := w.Worktree
	metadata, err := sandbox.WorktreeMetadata(tree.Path, tree.CommonDir, tree.GitDir, tree.Branch)
	if err != nil {
		return wipFailure(err)
	}

	commit, err := sandbox.CommitWIP(ctx, tree.Path, metadata, w.wipSubject())
	var refused *sandbox.CommitRefusedError
	var inProgress *sandbox.InProgressError
	switch {
	case errors.As(err, &inProgress):
		return wipOutcome{Message: "a " + inProgress.Operation + " was left in progress, so the changes stay uncommitted in the worktree; " +
			"finish or abort it there"}
	case errors.As(err, &refused):
		return wipOutcome{}
	case errors.Is(err, sandbox.ErrWIPCommitUnnamed):
		return wipOutcome{Message: "the WIP commit was made, but Git could not name it; it is the tip of the worker's branch"}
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
	blocked := request.wipBlocked
	snapshot := run.worker
	s.mu.Unlock()

	var outcome wipOutcome
	if blocked != "" {
		outcome = wipOutcome{Message: "no WIP commit was made: " + blocked + "; the changes stay uncommitted in the worktree"}
	} else {
		outcome = s.saveWIP(s.context, snapshot)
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
