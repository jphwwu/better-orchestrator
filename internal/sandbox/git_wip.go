package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// InProgressError is CommitWIP's refusal to commit while an operation that a
// commit would complete or confuse is in progress: a merge (a commit would
// finish it with the worker's unreviewed resolution), a cherry-pick, a revert,
// a rebase or a bisect.
type InProgressError struct{ Operation string }

func (e *InProgressError) Error() string { return "a " + e.Operation + " is in progress" }

// Why a WIP commit failed when Git did not say.
var (
	ErrWIPTimeout     = errors.New("the WIP commit took longer than 1 minute (a large directory that is not ignored?)")
	ErrWIPInterrupted = errors.New("the WIP commit was interrupted because the service is stopping")
	// ErrWIPCommitUnnamed means the commit was made but Git could not name it.
	ErrWIPCommitUnnamed = errors.New("the WIP commit was made, but Git could not name it; it is the tip of the branch")
	// ErrWIPUncertain means that Git was stopped and the branch has a new tip
	// that is not certainly the WIP commit.
	ErrWIPUncertain = errors.New("the WIP commit was stopped, and the branch has a new commit that is not certainly the WIP commit")
)

// operationMarkers are the entries of a worktree's Git directory that show an
// operation in progress. MERGE_HEAD is the one the broker's own merge writes.
var operationMarkers = []struct{ operation, marker string }{
	{"merge", "MERGE_HEAD"}, {"cherry-pick", "CHERRY_PICK_HEAD"}, {"revert", "REVERT_HEAD"},
	{"rebase", "rebase-merge"}, {"rebase", "rebase-apply"}, {"bisect", "BISECT_LOG"},
}

// OperationInProgress names the operation the worktree has in progress, such
// as "merge", or returns "". A merge is detected as the broker does:
// MERGE_HEAD in the worktree's Git directory. A marker that cannot be
// inspected is an error, so nothing is committed on a guess.
func OperationInProgress(metadata GitMetadata) (string, error) {
	for _, entry := range operationMarkers {
		_, err := os.Lstat(filepath.Join(metadata.GitDir, entry.marker))
		switch {
		case err == nil:
			return entry.operation, nil
		case !errors.Is(err, os.ErrNotExist):
			return "", err
		}
	}
	return "", nil
}

// wipInterruption names why a failed run did not finish: the caller's context
// ended, or the run used up RunTimeout. It returns nil for any other failure.
func wipInterruption(ctxErr error, elapsed time.Duration) error {
	switch {
	case ctxErr != nil:
		return ErrWIPInterrupted
	case elapsed >= RunTimeout:
		return ErrWIPTimeout
	}
	return nil
}

// CommitWIP commits everything the worktree has changed, tracked and
// untracked but not ignored, as one commit with message on the worker's
// branch. It returns the commit, or "" when nothing changed. It runs through
// the Git broker, so the commit has the same limits as a worker's own: the
// assigned branch, no hooks, no network.
//
// The commit is recorded as the service's WIP commit of the branch, which is
// what lets the worker dissolve it once with git reset --soft HEAD~1 (see
// dissolveWIPCommit). When that record cannot be written, CommitWIP returns the
// commit together with ErrWIPCommitUnrecorded.
//
// It never completes a merge, cherry-pick, revert, rebase or bisect: with one
// in progress it returns an *InProgressError and changes nothing. A writer started with commit:
// never gets a *CommitRefusedError. When it fails, the worktree and its index
// stay as they were.
func CommitWIP(ctx context.Context, checkout string, recorded GitMetadata, message string) (string, error) {
	if recorded.NoCommit {
		return "", &CommitRefusedError{}
	}
	if message == "" || strings.HasPrefix(message, "-") {
		return "", errors.New("the WIP commit needs a message that does not start with a dash")
	}
	if err := refuseOperationInProgress(recorded); err != nil {
		return "", err
	}

	steps := []brokerStep{{kind: commitWIP, args: []string{"commit", "--message", message}}}
	start := time.Now()
	result, broker, err := runBrokerSteps(ctx, ctx, steps, checkout, recorded)
	if err != nil || result.ExitCode != 0 {
		if interruption := wipInterruption(ctx.Err(), time.Since(start)); interruption != nil {
			return "", interruption
		}
	}
	switch {
	case err != nil:
		return "", err
	case result.ExitCode != 0:
		return "", fmt.Errorf("git exited with code %d: %s", result.ExitCode, strings.TrimSpace(result.Output))
	case broker.wipUncertain:
		return "", ErrWIPUncertain
	case broker.wipCommitted && broker.wipHeadErr != nil:
		return "", fmt.Errorf("%w: %v", ErrWIPCommitUnnamed, broker.wipHeadErr)
	case broker.wipRecordErr != nil:
		return broker.wipCommit, fmt.Errorf("%w: %v", ErrWIPCommitUnrecorded, broker.wipRecordErr)
	}
	return broker.wipCommit, nil
}

func refuseOperationInProgress(metadata GitMetadata) error {
	operation, err := OperationInProgress(metadata)
	switch {
	case err != nil:
		return fmt.Errorf("inspect the operations in progress: %w", err)
	case operation != "":
		return &InProgressError{Operation: operation}
	}
	return nil
}

// keepWIPCommit takes over a WIP commit whose Git was stopped after it had made
// it, as commitWorktreeAsWIP does with any other. Holding the index lock does
// not keep another process from moving the branch. So the new tip is this
// step's only if the step had started its commit, and the tip is the expected
// one (lookAfterStop) with this step's message, author and committer. Of any
// other tip nobody knows whose it is, and the worker may not dissolve it.
func (b *gitBroker) keepWIPCommit(step brokerStep, stopped stoppedCommit) {
	message := step.args[len(step.args)-1]
	if b.wipAuthors == "" || !stopped.published || strings.TrimSpace(stopped.text) != commitText(b.wipAuthors, message) {
		b.wipUncertain = true
		return
	}
	b.wipCommitted, b.wipCommit = true, stopped.commit
	b.wipRecordErr = b.recordWIPCommit(b.wipCommit)
}

// commitWorktreeAsWIP stages every change that is not ignored and commits it.
// The caller holds the index lock, so a failure publishes no index. The merge
// check repeats under the lock: another process can start a merge after
// CommitWIP looked.
func (b *gitBroker) commitWorktreeAsWIP(step brokerStep) (int, error) {
	if err := refuseOperationInProgress(b.metadata); err != nil {
		return 0, err
	}

	if code, err := b.stage([]string{"add", "--all"}); err != nil || code != 0 {
		return code, err
	}

	// Exit code 0: the index equals HEAD, nothing to commit.
	if code, err := b.run([]string{"diff", "--cached", "--quiet", "--ignore-submodules=none"}, nil, io.Discard, b.output); err != nil || code != 1 {
		return code, err
	}

	b.wipAuthors = b.authors()
	if code, err := b.commit(step); err != nil || code != 0 {
		return code, err
	}

	// HEAD has moved, so the index must be published even if Git cannot name
	// the commit: the step succeeds and CommitWIP reports the failure.
	b.wipCommitted = true
	head, err := b.query([]string{"rev-parse", "--verify", "HEAD"}, 0)
	if err != nil {
		b.wipHeadErr = err
		return 0, nil
	}
	b.wipCommit = strings.TrimSpace(head)
	// The record is what lets the worker dissolve the commit later. Without
	// it the commit still stands, and the step reports that.
	b.wipRecordErr = b.recordWIPCommit(b.wipCommit)
	return 0, nil
}
