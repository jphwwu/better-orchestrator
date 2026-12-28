package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// WorktreeChanges shows the three Git comparisons for a worker's assigned
// checkout and the untracked files Git sees there.
type WorktreeChanges struct {
	Path          string            `json:"path,omitempty"`
	Branch        string            `json:"branch,omitempty"`
	CurrentBranch string            `json:"current_branch,omitempty"`
	Revision      RequestRevision   `json:"revision,omitzero"`
	BaseCommit    string            `json:"base_commit,omitempty"`
	Committed     ChangeSet         `json:"committed"`
	Staged        ChangeSet         `json:"staged"`
	Unstaged      ChangeSet         `json:"unstaged"`
	Untracked     []string          `json:"untracked,omitempty"`
	Unavailable   string            `json:"unavailable,omitempty"`
	Recovery      *WorktreeRecovery `json:"recovery,omitempty"`
}

type ChangeSet struct {
	Files     []string `json:"files,omitempty"`
	Patch     string   `json:"patch,omitempty"`
	Truncated bool     `json:"truncated,omitempty"`
}

func (s *Service) ReviewWorktreeChanges(ctx context.Context, workerID string) (WorktreeChanges, error) {
	return s.inspectWorkerWorktree(ctx, workerID, inspectionOptions{patch: true, revision: true, recovery: true})
}

// SummarizeWorktreeChanges lists the changed and untracked files of a worker's
// worktree without patches and without the revision hashes. The TUI counts
// from it for every writing worker, so it stays cheap.
func (s *Service) SummarizeWorktreeChanges(ctx context.Context, workerID string) (WorktreeChanges, error) {
	return s.inspectWorkerWorktree(ctx, workerID, inspectionOptions{})
}

func (s *Service) inspectWorkerWorktree(ctx context.Context, workerID string, options inspectionOptions) (WorktreeChanges, error) {
	s.mu.Lock()
	run, err := s.workerLocked(workerID)
	if err != nil {
		s.mu.Unlock()
		return WorktreeChanges{}, err
	}

	worker := run.worker
	var hold string
	if options.recovery {
		hold = s.worktreeHoldLocked(worker)
	}
	s.mu.Unlock()
	changes := inspectWorktree(ctx, worker, options)
	if changes.Recovery != nil {
		s.mu.Lock()
		var request Request
		if latest := s.requests[worker.LatestRequestID]; latest != nil {
			request = latest.request
		}
		s.completeRecoveryLocked(changes.Recovery, worker, request, hold)
		s.mu.Unlock()
	}
	return changes, nil
}

type inspectionOptions struct {
	transfer *TransferEvidence
	patch    bool
	revision bool
	recovery bool
	review   *reviewCapture
	// head is the commit the committed comparison ends at; empty means HEAD.
	head string
}

func inspectWorktree(ctx context.Context, worker Worker, options inspectionOptions) WorktreeChanges {
	tree := worker.Worktree
	changes := WorktreeChanges{}
	if tree != nil {
		changes.Path, changes.Branch, changes.BaseCommit = tree.Path, tree.Branch, tree.BaseCommit
	}
	if options.recovery && worker.Role == writing {
		changes.Recovery = newWorktreeRecovery(worker)
		if changes.Recovery.Unavailable != "" {
			changes.Unavailable = changes.Recovery.Unavailable
			return changes
		}
	}
	switch {
	case worker.WorktreeRemoved:
		changes.Unavailable = "Worktree has been removed"
		return changes
	case tree == nil:
		changes.Unavailable = "No assigned worktree"
		return changes
	}

	if err := verifyWorktree(ctx, tree, worker.ID); err != nil {
		changes.Unavailable = fmt.Sprintf("Worktree changes unavailable: %s", err)
		if changes.Recovery != nil {
			changes.Recovery.Unavailable = changes.Unavailable
		}
		return changes
	}

	if changes.Recovery != nil {
		changes.Recovery.observeGit(tree.GitDir)
	}
	var before RequestRevision
	if options.revision {
		before = checkoutRevision(ctx, tree.Path)
	}

	if err := changes.inspect(ctx, tree, options); err != nil {
		changes.Unavailable = fmt.Sprintf("Worktree changes unavailable: %s", err)
	}

	if options.revision && changes.Unavailable == "" {
		if options.transfer != nil {
			// Keep replay inside the two observations, including for readers
			// that want only the assessment and file names.
			*options.transfer = changes.inspectTransfer(ctx, before)
		}
		changes.Revision = worktreeRevision(ctx, tree, worker.ID)
		if before != changes.Revision {
			changes.Revision.Unavailable = true
			changes.Unavailable = "Worktree changed during inspection. Inspect again."
		}
	}
	if r := changes.Recovery; r != nil {
		if changes.Unavailable == "" {
			branch, err := currentWorktreeBranch(ctx, tree.Path)
			if err != nil || changes.CurrentBranch != branch {
				changes.Unavailable = "Current branch changed or could not be verified during inspection. Inspect again."
			}
		}
		r.Head, r.CurrentBranch, r.Unavailable = cmp.Or(changes.Revision.Head, before.Head), changes.CurrentBranch, changes.Unavailable
		r.readWIP(tree.GitDir)
		r.observeGit(tree.GitDir)
	}
	return changes
}

func currentWorktreeBranch(ctx context.Context, path string) (string, error) {
	ref, err := symbolicHead(ctx, path)
	if err != nil {
		return "", err
	}
	return cmp.Or(strings.TrimPrefix(ref, "refs/heads/"), "(detached HEAD)"), nil
}

func (changes *WorktreeChanges) inspect(ctx context.Context, tree *Worktree, options inspectionOptions) error {
	var err error
	changes.CurrentBranch, err = currentWorktreeBranch(ctx, tree.Path)
	if err != nil {
		return err
	}

	env, release, err := reviewDiffEnvironment(ctx, tree.Path)
	if err != nil {
		return err
	}
	defer release()

	var pathspecs []string
	if options.review != nil {
		pathspecs = options.review.pathspecs
	}
	for _, comparison := range []struct {
		target *ChangeSet
		args   []string
	}{
		{&changes.Committed, []string{tree.BaseCommit, cmp.Or(options.head, "HEAD")}},
		{&changes.Staged, []string{"--cached", "HEAD"}},
		{&changes.Unstaged, nil},
	} {
		var err error
		if options.review != nil {
			err = options.review.inspectDiff(ctx, tree.Path, env, comparison.args, comparison.target)
		} else {
			include := options.patch || options.transfer != nil && comparison.target != &changes.Committed
			err = comparison.target.inspect(ctx, tree.Path, env, comparison.args, include)
		}
		if err != nil {
			return err
		}
	}

	dirtySubmodules, err := reviewDirtySubmodules(ctx, tree.Path, env, pathspecs)
	if err != nil {
		return err
	}
	if options.review != nil {
		patch := options.review.patch()
		changes.Unstaged.addDirtySubmodules(dirtySubmodules, patch)
		options.review.bytes += patch.size
		options.review.submodules = options.review.submodules || len(dirtySubmodules) > 0
	} else {
		patch := &limitedPatch{limit: int64(maxPatchBytes - len(changes.Unstaged.Patch))}
		if !options.patch && options.transfer == nil {
			patch = nil
		}
		changes.Unstaged.addDirtySubmodules(dirtySubmodules, patch)
	}

	untracked, err := reviewGit(ctx, tree.Path, env, append([]string{"ls-files", "--others", "--exclude-standard", "-z", "--"}, pathspecs...)...)
	changes.Untracked = splitGitRecords(untracked, "\x00")
	return err
}

func changeDiffArgs(comparison []string, format ...string) []string {
	args := []string{"diff", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--ignore-submodules=dirty", "--submodule=short"}
	args = append(args, format...)
	return append(append(args, comparison...), "--")
}

func (changes *ChangeSet) inspect(ctx context.Context, path string, env, comparison []string, includePatch bool) error {
	files, err := reviewGit(ctx, path, env, changeDiffArgs(comparison, "--name-only", "-z")...)
	if err != nil {
		return err
	}
	changes.Files = splitGitRecords(files, "\x00")
	if !includePatch || len(changes.Files) == 0 {
		return nil
	}

	return changes.readPatch(ctx, path, env, comparison, &limitedPatch{limit: maxPatchBytes})
}

func (changes *ChangeSet) readPatch(ctx context.Context, path string, env, comparison []string, patch *limitedPatch) error {
	if err := writeGitPatch(ctx, path, env, changeDiffArgs(comparison, "--patch"), patch); err != nil {
		return err
	}

	changes.Patch = patch.text.String()
	changes.Truncated = patch.truncated()
	return nil
}

func writeGitPatch(ctx context.Context, path string, env, args []string, patch *limitedPatch) error {
	command := reviewGitCommand(ctx, path, env, args...)
	var stderr strings.Builder
	command.Stdout, command.Stderr = patch, &stderr
	if err := command.Run(); err != nil {
		return fmt.Errorf("read Git patch: %w: %s", err, strings.TrimSpace(stderr.String()))
	}

	return nil
}

func (changes *ChangeSet) addDirtySubmodules(paths []string, patch *limitedPatch) {
	if len(paths) == 0 {
		return
	}

	for _, path := range paths {
		if !slices.Contains(changes.Files, path) {
			changes.Files = append(changes.Files, path)
		}
		if patch != nil {
			fmt.Fprintf(patch, "Submodule %s has local changes\n", strconv.Quote(path))
		}
	}

	if patch != nil {
		changes.Patch += patch.text.String()
		changes.Truncated = changes.Truncated || patch.truncated()
	}
}

func reviewGit(ctx context.Context, path string, env []string, args ...string) (string, error) {
	command := reviewGitCommand(ctx, path, env, args...)
	output, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return string(output), nil
}

func reviewGitCommand(ctx context.Context, path string, env []string, args ...string) *exec.Cmd {
	command := gitCommand(ctx, path, append([]string{"--no-pager", "--no-replace-objects", "-c", "core.fsmonitor=false"}, args...)...)
	command.Env = append(command.Env, env...)
	return command
}

func reviewGitEnvironment(ctx context.Context, path string) ([]string, error) {
	env := []string{"GIT_OPTIONAL_LOCKS=0", "GIT_NO_LAZY_FETCH=1", "LC_ALL=C"}
	keys, err := reviewGit(ctx, path, env, "config", "--name-only", "--null", "--list")
	if err != nil {
		return nil, err
	}

	// Diff and status can run a checkout's clean filters while reading files.
	count := 0
	for _, key := range splitGitRecords(keys, "\x00") {
		if !strings.HasPrefix(key, "filter.") {
			continue
		}

		var value string
		switch {
		case strings.HasSuffix(key, ".required"):
			value = "false"
		case strings.HasSuffix(key, ".clean"), strings.HasSuffix(key, ".process"):
		default:
			continue
		}

		index := strconv.Itoa(count)
		env = append(env, "GIT_CONFIG_KEY_"+index+"="+key, "GIT_CONFIG_VALUE_"+index+"="+value)
		count++
	}

	return append(env, "GIT_CONFIG_COUNT="+strconv.Itoa(count)), nil
}

func reviewDirtySubmodules(ctx context.Context, path string, env []string, pathspecs []string) ([]string, error) {
	entries, err := reviewGit(ctx, path, env, append([]string{"ls-files", "--stage", "-z", "--"}, pathspecs...)...)
	if err != nil {
		return nil, err
	}

	var dirty []string
	seen := map[string]bool{}
	for _, entry := range splitGitRecords(entries, "\x00") {
		metadata, name, ok := strings.Cut(entry, "\t")
		if !ok || !strings.HasPrefix(metadata, "160000 ") || seen[name] {
			continue
		}
		seen[name] = true

		submodule := filepath.Join(path, name)
		initialized, err := initializedReviewSubmodule(submodule)
		if err != nil {
			return nil, err
		}
		if !initialized {
			continue
		}

		modified, err := reviewSubmoduleDirty(ctx, submodule)
		if err != nil {
			return nil, err
		}
		if modified {
			dirty = append(dirty, name)
		}
	}

	return dirty, nil
}

func initializedReviewSubmodule(path string) (bool, error) {
	entry, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return false, nil
	}
	if err != nil || !entry.IsDir() {
		return false, err
	}

	resolved, err := filepath.EvalSymlinks(path)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return false, nil
	}
	if err != nil || resolved != path {
		return false, err
	}

	registration, err := os.Lstat(filepath.Join(path, ".git"))
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	return registration.IsDir() || registration.Mode().IsRegular(), nil
}

func reviewSubmoduleDirty(ctx context.Context, path string) (bool, error) {
	// Use this checkout's filter overrides before inspecting its files.
	env, err := reviewGitEnvironment(ctx, path)
	if err != nil {
		return false, err
	}

	status, err := reviewGit(ctx, path, env, "status", "--porcelain=v1", "-z", "--no-renames",
		"--ignore-submodules=dirty", "--untracked-files=normal")
	if err != nil || status != "" {
		return status != "", err
	}

	nested, err := reviewDirtySubmodules(ctx, path, env, nil)
	return len(nested) > 0, err
}

const maxPatchBytes = 64 * 1024

type limitedPatch struct {
	text  strings.Builder
	limit int64
	size  int64
}

func (patch *limitedPatch) Write(data []byte) (int, error) {
	length := min(int64(len(data)), patch.limit-int64(patch.text.Len()))
	patch.size += int64(len(data))
	patch.text.Write(data[:length])
	return len(data), nil
}

func (patch *limitedPatch) truncated() bool {
	return patch.size > patch.limit
}
