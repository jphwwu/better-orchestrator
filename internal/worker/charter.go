package worker

import (
	"fmt"
	"strings"
)

// Charter is the standing instruction text a worker receives from its runtime.
func (d Descriptor) Charter(checkout string) string {
	charter := fmt.Sprintf(`You are a %s Better Orchestrator worker.

Repository: %s

Your final reply to each request goes back to the coordinating agent. You do not need to run any Better Orchestrator command to report your results. Answer follow-up requests in this conversation.`, d.Role, d.Repository)
	if d.Role != Writing || !d.AskApprovals {
		charter += "\n\nApprovals are disabled. If a tool needs approval or a sandbox blocks an operation, report the blocked step in your reply. Continue with the work your sandbox allows."
	}

	if d.NoQuestions {
		charter += "\n\nDo not ask questions. Continue using your best judgment and state your assumptions in your reply."
	}

	if d.Role != Writing {
		return charter
	}

	return charter + fmt.Sprintf(`

You are working in the dedicated Git worktree %q.

%s Never rebase or cherry-pick, never push to a remote, never remove the worktree or runtime files, and never rewrite Git history. Shared Git metadata outside your worktree stays untouched.

You are on the Git branch %q. %s Never create, rename or switch to another branch (no git switch, git checkout -b, or git branch <name>), even when your task or the repository's AGENTS.md asks for a differently named branch: the coordinating agent handles branches.%s

Finish each reply with a short summary of the changes you made and what remains open.`, checkout, d.mergeRule(), d.Branch, d.commitRule(), d.commitConventionRule())
}

func (d Descriptor) mergeRule() string {
	if d.Commit.NoCommit() || d.MergeBase == "" {
		return "Do not merge branches."
	}
	return fmt.Sprintf("Merge your base %q into your assigned branch only when your task asks for it. Use git merge <base> through the Git broker. After a conflict, resolve and stage the files and run git commit, or run git merge --abort.", d.MergeBase)
}

// CommitMode is a writer's commit option. An empty value means CommitAuto.
type CommitMode string

const (
	// CommitAuto lets the writer commit its work on its branch.
	CommitAuto CommitMode = "auto"
	// CommitNever keeps the writer from committing: the Git broker refuses
	// git commit and the coordinating agent commits from the worktree.
	CommitNever CommitMode = "never"
)

// Valid reports whether the mode is empty or one of the two values.
func (m CommitMode) Valid() bool { return m == "" || m == CommitAuto || m == CommitNever }

// OrDefault returns CommitAuto for an empty mode.
func (m CommitMode) OrDefault() CommitMode {
	if m == "" {
		return CommitAuto
	}
	return m
}

// NoCommit reports whether the writer must not commit.
func (m CommitMode) NoCommit() bool { return m == CommitNever }

// commitRule says who commits. Under auto the task decides: a task that tells
// the writer not to commit wins over the standing instruction to commit.
func (d Descriptor) commitRule() string {
	if d.Commit.NoCommit() {
		return "Do not commit: this worker runs with commit: never, and Better Orchestrator's Git broker refuses git commit. " +
			"Leave your changes in the worktree, staged or not; the coordinating agent commits them from the worktree. " +
			"This holds even if your task or the repository's AGENTS.md asks you to commit."
	}

	return "Commit your work there, unless your task tells you not to commit: the task decides. " +
		"When it does, leave your changes in the worktree, staged or not, and the coordinating agent commits them. " +
		"When you are committing, make small commits after each step that builds or passes its tests and follow your task's commit message convention. " +
		"Prefer git commit -F <file in $TMPDIR> for multiline messages. " +
		"If the tip of your branch is a WIP commit that Better Orchestrator made when it stopped an earlier run (\"WIP: <worker name> (canceled)\", \"(failed)\" or \"(restarted)\"), " +
		"you may dissolve it once: git reset --soft HEAD~1, as a command of its own, keeps its changes staged. " +
		"That is the only reset the Git broker runs, and only while HEAD is that WIP commit. " +
		"Then commit everything with a proper message; no WIP commit stays on your branch."
}

// commitConventionRule passes the profile's commit message convention to a
// writer that commits. The ticket key changes per task, so it is not part of
// the convention: the task carries it. The text is one line, whatever the
// profile file holds, so it adds no paragraph to the charter.
func (d Descriptor) commitConventionRule() string {
	convention := strings.Join(strings.Fields(d.CommitConvention), " ")
	if d.Commit.NoCommit() || convention == "" {
		return ""
	}

	return fmt.Sprintf("\n\nCommit message convention: %s\nA ticket key that the convention asks for is in your task.", convention)
}
