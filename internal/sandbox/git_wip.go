package sandbox

import (
	"bytes"
	"context"
	"crypto/rand"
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
// The commit is recorded as the service's WIP commit of the branch, together
// with the request that recorded.WIPRequest names. That record is what lets
// the worker dissolve the commit once with git reset --soft HEAD~1 (see
// dissolveWIPCommit). When it cannot be written, CommitWIP returns the commit
// together with ErrWIPCommitUnrecorded.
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

// keepWIPCommit takes over a WIP publication interrupted after the ref
// changed. lookAfterStop verifies the exact object and recovers its index.
func (b *gitBroker) keepWIPCommit(stopped stoppedCommit) {
	wip := b.stepState.process.WIP
	if wip == nil || !stopped.published || stopped.commit != wip.Commit {
		b.wipUncertain = true
		return
	}
	b.wipCommit = wip.Commit
	b.wipRecordErr = b.recordWIPCommit(*wip)
}

// commitWorktreeAsWIP stages every change that is not ignored and commits it.
// The caller holds the index lock, so a failure publishes no index. The merge
// check repeats under the lock: another process can start a merge after
// CommitWIP looked.
func (b *gitBroker) commitWorktreeAsWIP(step brokerStep, expected expectedCommit) (int, error) {
	if err := refuseOperationInProgress(b.metadata); err != nil {
		return 0, err
	}
	if expected.err != nil {
		return 0, expected.err
	}

	if code, err := b.stage([]string{"add", "--all"}); err != nil || code != 0 {
		return code, err
	}

	// Exit code 0: the index equals HEAD, nothing to commit.
	if code, err := b.run([]string{"diff", "--cached", "--quiet", "--ignore-submodules=none"}, nil, io.Discard, b.output); err != nil || code != 1 {
		return code, err
	}

	tree, err := b.query([]string{"write-tree"}, 0)
	if err != nil {
		return 0, err
	}
	tree = strings.TrimSpace(tree)
	if !objectID.MatchString(tree) {
		return 0, errors.New("Git did not identify the staged WIP tree")
	}
	wip := wipRecord{Version: 1, Operation: rand.Text(), Request: b.metadata.WIPRequest, Branch: b.metadata.Branch, Before: expected.before}
	message := step.args[len(step.args)-1]
	args := []string{"commit-tree", tree, "-m", message, "-m", "Better-Orchestrator-WIP: " + wip.Operation}
	if wip.Before != "" {
		args = append(args, "-p", wip.Before)
	}
	var object bytes.Buffer
	if code, err := b.run(args, nil, &object, b.output); err != nil || code != 0 {
		return code, err
	}
	wip.Commit = strings.TrimSpace(object.String())
	if !wip.valid() {
		return 0, errors.New("Git did not identify the WIP commit")
	}
	if err := refuseOperationInProgress(b.metadata); err != nil {
		return 0, err
	}
	// The broker's process gate makes this intent durable before update-ref
	// can run. Object creation above cannot move any branch.
	b.stepState.process.Before = &wip.Before
	b.stepState.process.WIP = &wip
	old := wip.Before
	if old == "" {
		old = strings.Repeat("0", len(wip.Commit))
	}
	if code, err := b.run([]string{"update-ref", "--no-deref", "-m", "commit: " + strings.SplitN(message, "\n", 2)[0],
		"refs/heads/" + wip.Branch, wip.Commit, old}, nil, b.output, b.output); err != nil || code != 0 {
		return code, err
	}
	b.wipCommit = wip.Commit
	b.wipRecordErr = b.recordWIPCommit(wip)
	return 0, nil
}
