package core

import (
	"context"
	"errors"
)

// Git status can trust stale index metadata or ignore the executable bit.
// Compare the raw checkout tree (including symlink targets and modes) with
// the inspected commit, never a request snapshot, a diff or a passing check.
func checkRemovalContent(ctx context.Context, tree *Worktree, head string) error {
	const next = ". Save local work outside the worktree and verify the commit before retrying cleanup"
	ref, err := symbolicHead(ctx, tree.Path)
	if err != nil || ref != "refs/heads/"+tree.Branch {
		return errors.New("Cannot verify the checked-out branch" + next)
	}
	committed := commitContentTree(ctx, tree.Path, head)
	if committed == "" {
		return errors.New("Cannot read the committed tree" + next)
	}
	current := checkoutRevision(ctx, tree.Path)
	if !current.canMatch() || current.Tree == "" || current.Head != head {
		reason := "Cannot verify the worktree against the committed tree"
		if current.TreeError != "" {
			reason += ": " + current.TreeError
		}
		return errors.New(reason + next)
	}
	if current.Changes != "" || current.Tree != committed {
		return errors.New("Local files or executable modes differ from the committed tree" + next)
	}
	return nil
}
