package core

import (
	"context"
	"strings"
	"time"
)

// RequestWorktreeOutcome is captured when a writing request ends. An absent
// count or dirty flag is unknown if WorktreeOutcome says so. Old records
// carry none of these fields.
type RequestWorktreeOutcome struct {
	Commits         *int   `json:"commits,omitempty" jsonschema:"Worker commits made and still present at request end, excluding base merges and service WIP commits. Omitted when unknown or unrecorded."`
	Uncommitted     *bool  `json:"uncommitted,omitempty" jsonschema:"Whether the worktree had uncommitted changes at request end. Omitted when unknown or unrecorded."`
	WorktreeOutcome string `json:"worktree_outcome,omitempty" jsonschema:"Unknown when the service could not determine the commit count or uncommitted state."`
}

func captureRequestWorktreeOutcome(ctx context.Context, w Worker, r Request, finish RequestRevision, blocked bool) RequestWorktreeOutcome {
	if w.Role != writing {
		return RequestWorktreeOutcome{}
	}
	outcome := RequestWorktreeOutcome{WorktreeOutcome: "unknown"}
	if blocked || w.Worktree == nil || finish.Unavailable || (finish.Head == "" && !finish.Unborn) {
		return outcome
	}

	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	outcome.Uncommitted = finish.uncommitted(ctx, w.Worktree.Path)
	start := r.Revision
	if (start.Head == "" && !start.Unborn) || (start.Head != "" && finish.Unborn) || r.WIPMessage == unnamedWIPMessage || r.WIPMessage == uncertainWIPMessage {
		return outcome
	}
	count := 0
	if start.Head != finish.Head {
		env := []string{"GIT_NO_LAZY_FETCH=1"}
		args := []string{"rev-list", "--first-parent", "--no-merges", finish.Head}
		if start.Head != "" {
			if _, err := reviewGit(ctx, w.Worktree.Path, env, "merge-base", "--is-ancestor", start.Head, finish.Head); err != nil {
				return outcome
			}
			args = append(args, "^"+start.Head)
		}
		// The broker always makes a merge commit when it brings in the base.
		// First-parent history excludes the incoming side, including when
		// the base update could have been a fast-forward.
		commits, err := reviewGit(ctx, w.Worktree.Path, env, args...)
		if err != nil {
			return outcome
		}
		for _, commit := range strings.Fields(commits) {
			if commit != r.WIPCommit {
				count++
			}
		}
	}
	outcome.Commits = &count
	if outcome.Uncommitted != nil {
		outcome.WorktreeOutcome = ""
	}
	return outcome
}

// Earlier services inferred a clean worktree from Git status alone.
// Project uncertainty on reads, without editing history or reinterpreting a
// finished request from a checkout that may have changed or disappeared.
func (r Request) displayWorktreeOutcome() RequestWorktreeOutcome {
	outcome := r.RequestWorktreeOutcome.snapshot()
	finish := r.FinishedRevision
	if outcome.Uncommitted != nil && !*outcome.Uncommitted &&
		(!finish.canMatch() || finish.Unborn || finish.Changes != "" || r.CleanTree == "" || finish.Tree != r.CleanTree) {
		outcome.Uncommitted = nil
		outcome.WorktreeOutcome = "unknown"
	}
	return outcome
}

func (o RequestWorktreeOutcome) snapshot() RequestWorktreeOutcome {
	if o.Commits != nil {
		count := *o.Commits
		o.Commits = &count
	}
	if o.Uncommitted != nil {
		dirty := *o.Uncommitted
		o.Uncommitted = &dirty
	}
	return o
}
