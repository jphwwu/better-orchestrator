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
	"time"
)

// removeClosedWorktree removes the worktree and branch of a writer that was
// just closed, but only while nothing would be lost: no changed or untracked
// file, no unfinished Git operation, no stash of the branch, no other worker
// and no other process whose working directory is in the worktree. A branch at
// the base the worktree started from must have no other commit in a reflog;
// only .bo-out keeps it for ignored files. The result lists those removed.
// A branch beyond its base goes only when origin/main provably holds its work
// (proveInOriginMain), its reflogs list no discarded commit and the worktree
// holds no ignored file either. Otherwise everything stays, and the result
// says why. The worker has stopped when this runs.
//
// It never forces the removal of a worktree: the removal goes through the same
// checks as the cleanup of an archived worktree.
func (s *Service) removeClosedWorktree(caller context.Context, run *workerRun, result CloseResult) CloseResult {
	s.mu.Lock()
	worker, cleanup := run.worker, run.cleanupDone
	s.mu.Unlock()
	tree := worker.Worktree
	if worker.Role != writing || tree == nil {
		return result
	}

	ctx, cancel := context.WithTimeout(caller, cleanupTimeout)
	defer cancel()
	stop := context.AfterFunc(s.context, cancel)
	defer stop()

	// Reserve before the first Git probe. A second close must neither
	// inspect a disappearing checkout nor report that it was kept.
	review := cleanupReview{run: run, worker: worker, skipIgnored: true, allowMerged: true, authority: removalByClose, deleteBranch: true}
	if _, err := s.reserveRemoval(ctx, review); err != nil {
		s.mu.Lock()
		uncertain := s.removing[tree.Path] || run.worker.WorktreeRemoved || s.setAside[worker.ID] ||
			run.worker.WorktreeHandedTo != "" || run.worker.Worktree != tree || run.worker.OwnerID != worker.OwnerID
		s.mu.Unlock()
		reason := strings.TrimPrefix(err.Error(), "worktree is no longer eligible: ")
		return result.cleanupStopped(ctx, tree, reason, uncertain)
	}
	defer s.releaseRemoval(tree.Path)

	// A background cleanup may still launch the runtime in the checkout.
	if cleanup != nil {
		select {
		case <-cleanup:
		case <-ctx.Done():
			return result.cleanupStopped(ctx, tree, "waiting for runtime cleanup", worker.WorktreeRemoved)
		}
	}

	if worker.WorktreeRemoved {
		return s.closeRemovedWorktree(ctx, run, worker, result)
	}
	var ignored []string
	var merged bool
	review.beforeRemove = func(preview CleanupPreview) string {
		reason, files := closedWorktreeHolds(ctx, tree, preview)
		ignored, merged = files, preview.Integrated != ""
		return reason
	}
	if tree.Restored || tree.BaseCommit == "" {
		// The base of a restored worktree is the branch tip at restore time,
		// so a commit of the worker cannot be told from the base.
		review.blocked = "its base commit is unknown, because the worktree was rebuilt after a crash"
	}
	token, kept := s.reviewForRemoval(ctx, review)
	if kept != "" {
		return result.cleanupStopped(ctx, tree, kept, false)
	}
	outcome, err := s.removeReservedWorktree(ctx, review, tree, token)
	if err != nil {
		return result.cleanupStopped(ctx, tree, strings.TrimPrefix(err.Error(), "worktree is no longer eligible: "), outcome.removalStarted)
	}

	result.IgnoredFilesRemoved = ignored
	removed := "unchanged worktree " + tree.Path
	switch {
	case merged:
		removed = "merged worktree " + tree.Path
	case len(ignored) > 0:
		removed = "worktree " + tree.Path
	}
	result.Message += ". Removed its " + removed
	return s.confirmClosedBranch(ctx, worker, result, outcome.Warning)
}

const retryClose = " Check the checkout, git worktree list and the branch before retrying close."

func (result CloseResult) cleanupStopped(ctx context.Context, tree *Worktree, reason string, uncertain bool) CloseResult {
	// Two directories alone prove neither ownership nor the existence of
	// the branch. Only inspect within the remaining budget, never after Git
	// may have started removing the checkout.
	if !uncertain && cleanupContextError(ctx) == nil {
		path, pathErr := os.Lstat(tree.Path)
		registration, gitErr := os.Lstat(tree.GitDir)
		if pathErr != nil || gitErr != nil || !path.IsDir() || !registration.IsDir() {
			uncertain = true
		} else if err := verifyWorktree(ctx, tree, result.WorkerID); err != nil {
			uncertain = true
			if !strings.Contains(reason, err.Error()) {
				reason += ". Could not verify the checkout: " + err.Error()
			}
		} else if exists, err := worktreeBranchExists(ctx, tree.CommonDir, tree.Branch); err != nil {
			uncertain = true
			reason += ". Could not confirm the branch: " + err.Error()
		} else if !exists {
			uncertain = true
			reason += ". The recorded branch is missing"
		}
	}
	if err := cleanupContextError(ctx); err != nil {
		uncertain = true
		reason = cleanupInterruption(err) + ". " + reason
	}
	if uncertain {
		reason = strings.TrimSuffix(reason, ".") + "." + retryClose
		result.CleanupUnconfirmed = reason
		result.Message += fmt.Sprintf(". Cleanup unconfirmed for worktree %s and branch %s: %s", tree.Path, tree.Branch, reason)
		return result
	}
	result.WorktreeKept = reason
	result.Message += fmt.Sprintf(". Kept its worktree %s and branch %s: %s", tree.Path, tree.Branch, reason)
	return result
}

// A busy scheduler can deliver the timer after the deadline. Reject late
// observations even if the cancellation signal has not arrived yet.
func cleanupContextError(ctx context.Context) error {
	if err := context.Cause(ctx); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

func cleanupInterruption(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "Overall cleanup deadline exceeded"
	}
	return "Cleanup canceled"
}

// A repeated close may finish only a checked, still pending close. It never
// accepts a new branch or treats a replacement checkout as the original.
func (s *Service) closeRemovedWorktree(ctx context.Context, run *workerRun, worker Worker, result CloseResult) CloseResult {
	tree := worker.Worktree
	record, err := s.loadWorktreeRemoval(worker)
	if err != nil || record == nil || !worktreeWasRemoved(tree) {
		return result.cleanupStopped(ctx, tree, "could not verify the earlier removal", true)
	}
	phase, note := removalPhase(worker, record)
	if phase == removalHeld {
		return result.cleanupStopped(ctx, tree, note, true)
	}
	result.Message += ". Confirmed removal of worktree " + tree.Path
	if phase == removalBranchPending && record.Accepted.Authority == removalByClose {
		if err := s.resumePendingBranch(ctx, run, worker, *record); err != nil {
			return s.confirmClosedBranch(ctx, worker, result, err.Error())
		}
	}
	return s.confirmClosedBranch(ctx, worker, result, "")
}

func (s *Service) confirmClosedBranch(ctx context.Context, worker Worker, result CloseResult, warning string) CloseResult {
	tree := worker.Worktree
	result.WorktreeRemoved = true
	exists, err := worktreeBranchExists(ctx, tree.CommonDir, tree.Branch)
	interrupted := cleanupContextError(ctx)
	switch {
	case interrupted != nil || err != nil:
		reason := warning
		if reason == "" && err != nil {
			reason = err.Error()
		}
		if interrupted != nil {
			reason = cleanupInterruption(interrupted) + ". " + reason
		}
		result.CleanupUnconfirmed = reason + "." + retryClose
		result.Message += ". Removal of branch " + tree.Branch + " is unconfirmed: " + result.CleanupUnconfirmed
	case exists:
		reason := s.removalNote(worker)
		if reason == "" {
			reason = "inspect the branch before manual cleanup"
		}
		result.Message += "; kept branch " + tree.Branch + " (" + reason + ")"
	default:
		result.BranchRemoved = true
		result.Message += " and branch " + tree.Branch
	}
	if warning != "" && err == nil && interrupted == nil {
		result.Message += ". " + warning + "." + retryClose
	}
	result.Message += ignoredFilesNote(result.IgnoredFilesRemoved)
	return result
}

// maxNamedIgnoredFiles is how many ignored entries a close names in its message.
const maxNamedIgnoredFiles = 5

// ignoredFilesKept names the first ignored entries that keep a worktree.
func ignoredFilesKept(ignored []string) string {
	return " (" + strings.Join(ignored[:min(len(ignored), maxNamedIgnoredFiles)], ", ") + ")"
}

// ignoredFilesNote names the ignored entries a removal deleted, as
// " (ignored files deleted: .env, node_modules/ and 2 more)", or returns "".
func ignoredFilesNote(ignored []string) string {
	if len(ignored) == 0 {
		return ""
	}

	shown := ignored[:min(len(ignored), maxNamedIgnoredFiles)]
	note := " (ignored files deleted: " + strings.Join(shown, ", ")
	if more := len(ignored) - len(shown); more > 0 {
		note += fmt.Sprintf(" and %d more", more)
	}

	return note + ")"
}

// closedWorktreeHolds returns what keeps a closed worker's worktree from being
// removed beyond what the cleanup review checks, or "". It runs while the
// worktree is locked and was inspected again, so it is the last look before
// Git removes it.
//
// It also returns the top-level entries Git ignores in the worktree, which the
// removal deletes with it.
func closedWorktreeHolds(ctx context.Context, tree *Worktree, preview CleanupPreview) (reason string, ignored []string) {
	if tree.BaseCommit == "" {
		return "its base commit is unknown", nil
	}
	moved := preview.Head != tree.BaseCommit
	if moved && preview.Integrated == "" {
		reason = "the branch moved beyond its base"
		if preview.notMerged != "" {
			reason += " and is " + preview.notMerged
		}
		return reason, nil
	}
	if state := unfinishedGitOperation(tree.GitDir); state != "" {
		return "a Git operation is unfinished (" + state + ")", nil
	}

	// A commit that was reset away is on no branch, but a reflog still
	// lists it, and removing the worktree and the branch removes both reflogs.
	for _, ref := range []string{"refs/heads/" + tree.Branch, "HEAD"} {
		var lost bool
		var err error
		if moved {
			lost, err = reflogHoldsLostCommits(ctx, tree.CommonDir, tree.Path, ref, preview.Head)
		} else {
			lost, err = reflogHoldsOtherCommits(ctx, tree, ref)
		}
		if err != nil {
			return "could not check the reflog of " + ref + ": " + err.Error(), nil
		}
		if lost {
			return "the branch reflog holds commits that are no longer on it", nil
		}
	}

	stashed, err := branchHasStash(ctx, tree)
	if err != nil {
		return "could not check for a stash of the branch: " + err.Error(), nil
	}
	if stashed {
		return "the branch has a stash", nil
	}

	processes, err := processesInDirectory(ctx, tree.Path)
	if err != nil {
		return "could not check which processes use it: " + err.Error(), nil
	}
	if len(processes) > 0 {
		return "another process has it as its working directory (" + strings.Join(processes, ", ") + ")", nil
	}

	ignored, err = ignoredEntries(ctx, tree.Path)
	if err != nil {
		return "could not list its ignored files: " + err.Error(), nil
	}
	// A writer can leave local output even in a Git-clean checkout. Check
	// the entry itself, including a dangling link, without inspecting its target.
	if info, err := os.Lstat(filepath.Join(tree.Path, ".bo-out")); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return ".bo-out is a symbolic link. Do not follow it", nil
		}
		return "it holds .bo-out. Inspect the writer's output before cleanup", nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "could not check .bo-out: " + err.Error(), nil
	}
	// The permission to delete ignored files covers an unchanged worktree only.
	if moved && len(ignored) > 0 {
		return "it holds ignored files, which a merged worktree does not lose without you" + ignoredFilesKept(ignored), nil
	}

	return "", ignored
}

// reflogHoldsOtherCommits reports whether the reflog of ref, read in the
// worktree, lists a commit other than the base the worktree started from.
func reflogHoldsOtherCommits(ctx context.Context, tree *Worktree, ref string) (bool, error) {
	commits, err := gitOutput(ctx, tree.Path, "rev-list", "-g", ref)
	if err != nil {
		return false, err
	}
	for _, commit := range splitGitRecords(commits, "\n") {
		if commit != tree.BaseCommit {
			return true, nil
		}
	}

	return false, nil
}

// ignoredEntries lists what Git ignores in the worktree, collapsed to
// top-level entries: a directory shows as "node_modules/".
func ignoredEntries(ctx context.Context, path string) ([]string, error) {
	env, err := reviewGitEnvironment(ctx, path)
	if err != nil {
		return nil, err
	}
	status, err := reviewGit(ctx, path, env, "status", "--porcelain=v1", "-z", "--no-renames",
		"--untracked-files=normal", "--ignored=matching", "--ignore-submodules=dirty")
	if err != nil {
		return nil, err
	}

	var ignored []string
	for _, entry := range splitGitRecords(status, "\x00") {
		if name, found := strings.CutPrefix(entry, "!! "); found {
			ignored = append(ignored, name)
		}
	}

	return ignored, nil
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
	return branchStashed(ctx, tree.Path, tree.Branch)
}

// branchStashed is branchHasStash read from any checkout or the repository.
func branchStashed(ctx context.Context, dir, branch string) (bool, error) {
	entries, err := gitOutput(ctx, dir, "stash", "list", "--format=%gs")
	if err != nil {
		return false, err
	}
	for _, subject := range splitGitRecords(entries, "\n") {
		if strings.HasPrefix(subject, "WIP on "+branch+":") || strings.HasPrefix(subject, "On "+branch+":") {
			return true, nil
		}
	}

	return false, nil
}

func worktreeBranchExists(ctx context.Context, commonDir, branch string) (bool, error) {
	if commonDir == "" {
		return false, errors.New("no recorded common Git directory")
	}
	_, err := gitOutput(ctx, commonDir, "--git-dir=.", "show-ref", "--exists", "refs/heads/"+branch)
	if exitedWith(err, 2) {
		logPath := filepath.Join(commonDir, "logs", "refs", "heads", filepath.FromSlash(branch))
		if _, err := os.Lstat(logPath); !errors.Is(err, os.ErrNotExist) {
			return false, errors.New("cannot confirm removal of the branch reflog")
		}
		return false, nil
	}
	return err == nil, err
}

// lsofTimeout is how long the listing of working directories may take.
const lsofTimeout = 3 * time.Second

// processesInDirectory lists the processes, as "name pid", that have path or a
// directory below it as their working directory. It fails when it cannot tell,
// as without lsof.
func processesInDirectory(parent context.Context, path string) ([]string, error) {
	ctx, cancel := context.WithTimeout(parent, lsofTimeout)
	defer cancel()

	list := exec.CommandContext(ctx, "lsof", "-b", "-n", "-P", "-d", "cwd", "-F", "pcn")
	list.WaitDelay = time.Second
	output, err := list.Output()
	// A partial listing can miss a process even when it contains valid rows.
	// The parent can run out of time before lsof gets its own three seconds.
	if stopped := cleanupContextError(parent); stopped != nil {
		return nil, fmt.Errorf("lsof interrupted: %w", stopped)
	}
	if stopped := cleanupContextError(ctx); stopped != nil {
		return nil, fmt.Errorf("lsof exceeded its %s process check limit: %w. Retry close when the load drops", lsofTimeout, stopped)
	}
	if err != nil {
		return nil, fmt.Errorf("lsof: %w. Check the process listing before retrying close", err)
	}
	if len(output) == 0 || output[len(output)-1] != '\n' {
		return nil, errors.New("lsof returned an incomplete listing. Check it before retrying close")
	}

	var found []string
	var listed bool
	var pid, command string
	scanner := bufio.NewScanner(strings.NewReader(string(output)))
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}
		switch line[0] {
		case 'p':
			if pid != "" && !listed {
				return nil, errors.New("lsof returned an incomplete process record")
			}
			pid, command, listed = line[1:], "", false
			if _, err := strconv.Atoi(pid); err != nil {
				return nil, errors.New("lsof returned an invalid process id")
			}
		case 'c':
			command = line[1:]
		case 'n':
			name := line[1:]
			if pid == "" || name == "" {
				return nil, errors.New("lsof returned an incomplete process record")
			}
			listed = true
			if name == path || strings.HasPrefix(name, path+string(filepath.Separator)) {
				found = append(found, command+" "+pid)
			}
		}
	}

	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if !listed {
		return nil, errors.New("lsof returned no working directories. Check it before retrying close")
	}
	return found, cleanupContextError(ctx)
}
