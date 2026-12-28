package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// closedWorkerError refuses a follow-up to a closed worker. It carries a copy
// of the worker, so the explanation can inspect Git without the service lock.
type closedWorkerError struct{ worker Worker }

func newClosedWorkerError(w Worker) *closedWorkerError {
	w.Worktree = clonePtr(w.Worktree)
	return &closedWorkerError{worker: w}
}

func (e *closedWorkerError) Error() string { return errWorkerClosed.Error() }

func (e *closedWorkerError) Unwrap() error { return errWorkerClosed }

// explain names who closed the worker, when and why, and how to go on. Closure
// details are in the text because clients receive only the error message.
func (e *closedWorkerError) explain(ctx context.Context) error {
	w := e.worker
	closedAt := "not recorded"
	if !w.ClosedAt.IsZero() {
		closedAt = w.ClosedAt.Format(time.RFC3339)
	}
	when := ""
	if w.StartupFailed {
		when = " during startup"
	}
	return fmt.Errorf("%w%s (closed_by: %s; closed_at: %s; close_reason: %s). %s", errWorkerClosed, when,
		cmp.Or(string(w.ClosedBy), "not recorded"), closedAt, cmp.Or(w.CloseReason, "none recorded"), continuation(ctx, w))
}

// continuation suggests a safe way to go on after a closed worker. It names a
// branch as base only after finding it.
func continuation(ctx context.Context, w Worker) string {
	switch {
	case w.StartupFailed:
		// Even if the recorded branch exists after rollback, its
		// name may have been reused for an unrelated checkout.
		return fmt.Sprintf("Check the original request with status %s (MCP request_status). If still needed, start a new %s worker with the full task.", w.LatestRequestID, w.Role)
	case w.WorktreeHandedTo != "":
		return "It handed its worktree and branch to worker " + w.WorktreeHandedTo + "; send the follow-up there."
	case strings.HasPrefix(w.CloseReason, restartedReasonPrefix):
		return "Send the follow-up to the worker that close_reason names."
	case w.Role != writing:
		return "Start a new read-only worker and put the context it needs into the task."
	case w.Worktree == nil:
		return "It has no recorded branch; start a new writing worker from the branch that holds the result."
	}

	branch := w.Worktree.Branch
	ctx, cancel := context.WithTimeout(ctx, cleanupTimeout)
	defer cancel()
	// Without a recorded Git directory the check would run in the service's own.
	err := errors.New("no Git directory recorded")
	if w.Worktree.CommonDir != "" {
		// --exists distinguishes an absent ref (exit 2) from a failed check.
		_, err = gitOutput(ctx, w.Worktree.CommonDir, "--git-dir=.", "show-ref", "--exists", "refs/heads/"+branch)
	}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit) && exit.ExitCode() == 2:
		return "Its branch " + branch + " no longer exists, so it cannot be continued from there; start a new writing worker from the branch that holds the result."
	case err != nil:
		return "Its branch " + branch + " could not be checked; confirm that it exists before you use it as the base of a new writing worker."
	}

	next := fmt.Sprintf("To continue, start a new writing worker (start_worker, CLI start) for repository %s with base refs/heads/%s; "+
		"it starts from that branch's commits on a branch of its own. If the branch was merged since, compare it with the target first.", w.Repository, branch)
	if _, err := os.Lstat(w.Worktree.Path); err == nil && !w.WorktreeRemoved {
		next += " Uncommitted files in " + w.Worktree.Path + " are not part of it."
	}
	if w.ClosedBy == ServiceActor && w.RunLabel != "" {
		next += fmt.Sprintf(" Give it run_label %q and keep_run_open (CLI --run and --keep-run-open) so the run's writers are not closed automatically again.", w.RunLabel)
	}
	return next
}
