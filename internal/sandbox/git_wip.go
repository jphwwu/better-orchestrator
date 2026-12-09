package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ErrMergeInProgress is CommitWIP's refusal to commit while a merge is in
// progress: a commit would finish the merge, with the worker's unreviewed
// resolution.
var ErrMergeInProgress = errors.New("a merge is in progress")

// MergeInProgress reports whether the worktree has a merge in progress, as
// the broker detects it: MERGE_HEAD in the worktree's Git directory. A
// MERGE_HEAD the broker cannot inspect counts as a merge in progress.
func MergeInProgress(metadata GitMetadata) (bool, error) {
	_, err := os.Lstat(filepath.Join(metadata.GitDir, "MERGE_HEAD"))
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	default:
		return true, err
	}
}

// CommitWIP commits everything the worktree has changed, tracked and
// untracked but not ignored, as one commit with message on the worker's
// branch. It returns the commit, or "" when nothing changed. It runs through
// the Git broker, so the commit has the same limits as a worker's own: the
// assigned branch, no hooks, no network.
//
// It never completes a merge: with a merge in progress it returns
// ErrMergeInProgress and changes nothing. A writer started with commit:
// never gets a *CommitRefusedError. When it fails, the worktree and its index
// stay as they were.
func CommitWIP(ctx context.Context, checkout string, recorded GitMetadata, message string) (string, error) {
	if recorded.NoCommit {
		return "", &CommitRefusedError{}
	}
	if message == "" || strings.HasPrefix(message, "-") {
		return "", errors.New("the WIP commit needs a message that does not start with a dash")
	}
	if merging, err := MergeInProgress(recorded); err != nil {
		return "", fmt.Errorf("inspect the merge state: %w", err)
	} else if merging {
		return "", ErrMergeInProgress
	}

	steps := []brokerStep{{kind: commitWIP, args: []string{"commit", "--message", message}}}
	result, broker, err := runBrokerSteps(ctx, steps, checkout, recorded)
	switch {
	case err != nil:
		return "", err
	case result.ExitCode != 0:
		return "", fmt.Errorf("git exited with code %d: %s", result.ExitCode, strings.TrimSpace(result.Output))
	}
	return broker.wipCommit, nil
}

// commitWorktreeAsWIP stages every change that is not ignored and commits it.
// The caller holds the index lock, so a failure publishes no index. The merge
// check repeats under the lock: another process can start a merge after
// CommitWIP looked.
func (b *gitBroker) commitWorktreeAsWIP(step brokerStep) (int, error) {
	if merging, err := MergeInProgress(b.metadata); err != nil {
		return 0, fmt.Errorf("inspect the merge state: %w", err)
	} else if merging {
		return 0, ErrMergeInProgress
	}

	if code, err := b.stage([]string{"add", "--all"}); err != nil || code != 0 {
		return code, err
	}

	// Exit code 0: the index equals HEAD, nothing to commit.
	if code, err := b.run([]string{"diff", "--cached", "--quiet", "--ignore-submodules=none"}, nil, io.Discard, b.output); err != nil || code != 1 {
		return code, err
	}

	if code, err := b.commit(step); err != nil || code != 0 {
		return code, err
	}

	head, err := b.query([]string{"rev-parse", "--verify", "HEAD"}, 0)
	if err != nil {
		return 0, err
	}
	b.wipCommit = strings.TrimSpace(head)
	return 0, nil
}
