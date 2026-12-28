package core

import (
	"context"
	"errors"
	"strings"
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
	committed, err := reviewGit(ctx, tree.Path, []string{"GIT_NO_LAZY_FETCH=1"}, "rev-parse", "--verify", head+"^{tree}")
	if err != nil || head == "" || strings.TrimSpace(committed) == "" {
		return errors.New("Cannot read the committed tree" + next)
	}
	current := checkoutRevision(ctx, tree.Path)
	if !current.canMatch() || current.Tree == "" || current.Head != head {
		return errors.New("Cannot verify the worktree against the committed tree" + next)
	}
	if current.Changes != "" || current.Tree != strings.TrimSpace(committed) {
		return errors.New("Local files or executable modes differ from the committed tree" + next)
	}
	return nil
}
