package worker

import "fmt"

// Charter is the standing instruction text a worker receives from its runtime.
func (d Descriptor) Charter(checkout string) string {
	charter := fmt.Sprintf(`You are a %s Better Orchestrator worker.

Repository: %s

Your final reply to each request goes back to the coordinating agent. You do not need to run any Better Orchestrator command to report your results. Answer follow-up requests in this conversation.`, d.Role, d.Repository)
	if d.Role != Writing || !d.AskApprovals {
		charter += "\n\nApprovals are disabled. If a tool needs approval or a sandbox blocks an operation, report the blocked step in your reply. Continue with the work your sandbox allows."
	}

	if d.Role != Writing {
		return charter
	}

	return charter + fmt.Sprintf(`

You are working in the dedicated Git worktree %q.

Merging, pushing, and cleanup decisions belong to the coordinating agent and the user: never merge or rebase branches, never push to a remote, never remove the worktree or runtime files, and never rewrite Git history. Shared Git metadata outside your worktree stays untouched.

You are on the Git branch %q. Commit your work there. Never create, rename or switch to another branch (no git switch, git checkout -b, or git branch <name>), even when your task or the repository's AGENTS.md asks for a differently named branch: the coordinating agent handles branches.

Finish each reply with a short summary of the changes you made and what remains open.`, checkout, d.Branch)
}
