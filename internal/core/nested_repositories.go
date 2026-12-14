package core

import (
	"log"
	"path/filepath"

	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// nestedRepositoryReason tells the user and the coordinating agent why a
// worker's nested repository was moved aside.
const nestedRepositoryReason = "A Git repository inside the worktree carries configuration the worker wrote; " +
	"git commands in the worktree, including yours, would run it outside the sandbox. " +
	"Better Orchestrator renamed it with the suffix " + sandbox.QuarantineSuffix +
	", or removed a symbolic link out of the worktree to a repository or to a place where workers can write " +
	"and left a note in a directory under the link's name with that suffix."

// runningToolStatuses are the tool states that do not end a tool call.
var runningToolStatuses = map[string]bool{"": true, "running": true, "pending": true, "in_progress": true, "inProgress": true}

// checkNestedRepositoriesAfter runs the worktree checks when a writing
// worker's tool call ends.
func (s *Service) checkNestedRepositoriesAfter(run *workerRun, request *requestRun, update runtime.ToolUpdate) {
	if update.ItemID != "" && !runningToolStatuses[update.Status] {
		if err := s.quarantineNestedRepositories(run, request); err != nil {
			log.Printf("check worktree: %v", err)
		}
	}
}

// quarantineNestedRepositories moves aside every nested repository in a
// writing worker's worktree and records each one in the request, where the
// TUI shows it as an operation denied with its reason. No worker sandbox
// can stop every way a nested repository appears (Codex's allows creating
// one, and OpenCode's and Claude Code's allow moving one in), so the check
// runs after every tool call and at the end of each request.
func (s *Service) quarantineNestedRepositories(run *workerRun, request *requestRun) error {
	s.mu.Lock()
	tree, role := run.worker.Worktree, run.worker.Role
	s.mu.Unlock()
	if tree == nil || role != "writing" {
		return nil
	}

	moved, err := sandbox.QuarantineNestedRepositories(tree.Path, s.copilotHomes()...)
	observer := s.approvalObserver(run, request)
	for _, path := range moved {
		observer.Denied("", runtime.Operation{
			ItemID: "nested-repository", Kind: "nested repository", Command: path, Cwd: tree.Path,
			Purpose: "Keep a worker-written Git configuration out of git commands in the worktree",
			Rights:  "None: the repository was moved aside, or the link removed",
		}, nestedRepositoryReason)
	}
	return err
}

// copilotHomes are the directories of the Copilot homes of every service of
// the user, also of one that starts later: a worktree of one service can
// hold a link into a home of another.
func (s *Service) copilotHomes() []string {
	var homes []string
	for _, directory := range s.stateDirectories() {
		homes = append(homes, copilot.Homes(directory), copilot.Homes(filepath.Join(directory, SessionsDirectory, "*")))
	}
	return homes
}
