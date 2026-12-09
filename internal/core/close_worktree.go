package core

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// removeClosedWorktree removes the worktree and branch of a writer that was
// just closed, but only while they hold nothing: no changed or untracked file
// (files Git ignores do not count), no commit beyond the base the worktree
// started from, no unfinished Git operation, no stash of the branch and no
// other process whose working directory is in the worktree. Otherwise
// everything stays, and the result says why. The worker has stopped when this
// runs.
//
// It never forces the removal of a worktree and never deletes a branch that
// moved off its base commit: the removal goes through the same checks as the
// cleanup of an archived worktree.
func (s *Service) removeClosedWorktree(run *workerRun, result CloseResult) CloseResult {
	s.mu.Lock()
	worker := run.worker
	review := cleanupReview{run: run, worker: worker, skipIgnored: true}
	review.blocked = s.cleanupBlockerLocked(run, nil)
	s.mu.Unlock()

	tree := worker.Worktree
	if worker.Role != writing || tree == nil || worker.WorktreeRemoved {
		return result
	}

	ctx, cancel := context.WithTimeout(s.context, cleanupTimeout)
	defer cancel()

	review.beforeRemove = func(preview CleanupPreview) string { return closedWorktreeHolds(ctx, tree, preview) }
	if tree.Restored {
		// The base of a restored worktree is the branch tip at restore time,
		// so a commit of the worker cannot be told from the base.
		review.blocked = "its base commit is unknown, because the worktree was rebuilt after a crash"
	}
	if kept := s.removeReviewedWorktree(ctx, review); kept != "" {
		result.WorktreeKept = kept
		result.Message += fmt.Sprintf(". Kept its worktree %s and branch %s: %s", tree.Path, tree.Branch, kept)
		return result
	}

	result.WorktreeRemoved = true
	if worktreeBranchExists(ctx, worker.Repository, tree.Branch) {
		result.Message += fmt.Sprintf(". Removed its unchanged worktree %s; kept branch %s", tree.Path, tree.Branch)
		return result
	}

	result.BranchRemoved = true
	result.Message += fmt.Sprintf(". Removed its unchanged worktree %s and branch %s", tree.Path, tree.Branch)
	return result
}

// closedWorktreeHolds returns what keeps a closed worker's worktree from being
// removed beyond what the cleanup review checks, or "". It runs while the
// worktree is locked and was inspected again, so it is the last look before
// Git removes it.
func closedWorktreeHolds(ctx context.Context, tree *Worktree, preview CleanupPreview) string {
	if tree.BaseCommit == "" || preview.Head != tree.BaseCommit {
		return "the branch has a commit beyond its base"
	}
	if state := unfinishedGitOperation(tree.GitDir); state != "" {
		return "a Git operation is unfinished (" + state + ")"
	}

	stashed, err := branchHasStash(ctx, tree)
	if err != nil {
		return "could not check for a stash of the branch: " + err.Error()
	}
	if stashed {
		return "the branch has a stash"
	}

	processes, err := processesInDirectory(ctx, tree.Path)
	if err != nil {
		return "could not check which processes use it: " + err.Error()
	}
	if len(processes) > 0 {
		return "another process has it as its working directory (" + strings.Join(processes, ", ") + ")"
	}

	return ""
}

// unfinishedGitOperationFiles are the entries of a worktree's own Git
// directory that exist only while a merge, cherry-pick, revert, rebase, bisect
// or sequencer run is unfinished, or while Git writes the index.
var unfinishedGitOperationFiles = map[string]string{
	"MERGE_HEAD":       "merge",
	"CHERRY_PICK_HEAD": "cherry-pick",
	"REVERT_HEAD":      "revert",
	"REBASE_HEAD":      "rebase",
	"rebase-merge":     "rebase",
	"rebase-apply":     "rebase or patch",
	"BISECT_LOG":       "bisect",
	"sequencer":        "cherry-pick or revert sequence",
	"index.lock":       "Git is writing the index",
}

// unfinishedGitOperation names the operation a worktree's Git directory shows
// as unfinished, or returns "". A directory it cannot read counts as one.
func unfinishedGitOperation(gitDir string) string {
	for name, state := range unfinishedGitOperationFiles {
		if _, err := os.Lstat(filepath.Join(gitDir, name)); !errors.Is(err, os.ErrNotExist) {
			return state
		}
	}

	return ""
}

// branchHasStash reports whether a stash entry was made on the worktree's
// branch. The stash is shared by every worktree of the repository, so an entry
// is matched to the branch by the name Git records in its subject.
func branchHasStash(ctx context.Context, tree *Worktree) (bool, error) {
	entries, err := gitOutput(ctx, tree.Path, "stash", "list", "--format=%gs")
	if err != nil {
		return false, err
	}
	for _, subject := range splitGitRecords(entries, "\n") {
		if strings.HasPrefix(subject, "WIP on "+tree.Branch+":") || strings.HasPrefix(subject, "On "+tree.Branch+":") {
			return true, nil
		}
	}

	return false, nil
}

func worktreeBranchExists(ctx context.Context, repository, branch string) bool {
	if _, err := os.Stat(repository); err != nil {
		return true
	}
	_, err := gitOutput(ctx, repository, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	var exit *exec.ExitError
	return !errors.As(err, &exit) || exit.ExitCode() != 1
}

// processesInDirectory lists the processes, as "name pid", that have path or a
// directory below it as their working directory. It fails when it cannot tell,
// as without lsof.
func processesInDirectory(ctx context.Context, path string) ([]string, error) {
	output, err := exec.CommandContext(ctx, "lsof", "-n", "-P", "-d", "cwd", "-F", "pcn").Output()
	var exit *exec.ExitError
	if err != nil && !(errors.As(err, &exit) && len(output) > 0) {
		// lsof exits non-zero when it could not read some processes; with no
		// output at all it told nothing, since it lists at least itself.
		return nil, fmt.Errorf("lsof: %w", err)
	}

	var found []string
	var pid, command string
	scanner := bufio.NewScanner(strings.NewReader(string(output)))
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}
		switch line[0] {
		case 'p':
			pid, command = line[1:], ""
		case 'c':
			command = line[1:]
		case 'n':
			name := line[1:]
			if name == path || strings.HasPrefix(name, path+string(filepath.Separator)) {
				if _, err := strconv.Atoi(pid); err != nil {
					return nil, fmt.Errorf("lsof: unexpected process id %q", pid)
				}
				found = append(found, command+" "+pid)
			}
		}
	}

	return found, scanner.Err()
}
