package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const worktreeOwnerFile = "better-orchestrator-owner"

// Worktree records the checkout and Git registration created for a writing worker.
type Worktree struct {
	Path   string `json:"path"`
	Branch string `json:"branch"`
	// MergeBaseRef is set only for an explicitly selected, named --base.
	MergeBaseRef string `json:"merge_base_ref,omitempty"`
	BaseRef      string `json:"base_ref,omitempty"`
	BaseCommit   string `json:"base_commit"`
	// Restored marks a checkout rebuilt after a crash before it was
	// recorded. Its BaseCommit was derived from the branch tip, not recorded
	// when the worktree was created.
	Restored  bool   `json:"restored,omitempty"`
	CommonDir string `json:"common_dir"`
	GitDir    string `json:"git_dir"`
}

func (s *Service) releaseSourceCheckout(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.startingFrom[path] == 1 {
		delete(s.startingFrom, path)
		return
	}

	s.startingFrom[path]--
}

// worktreeBase is the start point the caller chose with the base option. The
// zero value starts the worktree from the checkout's HEAD.
type worktreeBase struct {
	Ref    string
	Commit string
}

// resolveWorktreeBase resolves a caller-chosen ref to a commit. It does not
// fetch, so a remote-tracking ref is as current as the last fetch.
func resolveWorktreeBase(ctx context.Context, repository, ref string) (worktreeBase, error) {
	if strings.HasPrefix(ref, "-") {
		return worktreeBase{}, fmt.Errorf("base %q is not a Git ref", ref)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	commit, err := gitOutput(ctx, repository, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		return worktreeBase{}, fmt.Errorf("base %q does not resolve to a commit in %s; fetch first if it is a remote ref", ref, repository)
	}

	// A bare ref such as HEAD or origin/main would later resolve in whatever
	// checkout cleanup runs in. Record the full ref name; a SHA or HEAD~1 has
	// none, so the recorded commit stands.
	full, err := gitOutput(ctx, repository, "rev-parse", "--symbolic-full-name", ref)
	if err != nil {
		full = ""
	}
	full, _, _ = strings.Cut(full, "\n")
	if !strings.HasPrefix(full, "refs/") {
		full = ""
	}

	return worktreeBase{Ref: full, Commit: commit}, nil
}

func (s *Service) createWorktree(ctx context.Context, repository, workerID string, chosen worktreeBase) (*Worktree, error) {
	return s.createWorktreeWithParent(ctx, repository, workerID, chosen, false)
}

// createWorktreeWithParent is createWorktree. closedParent puts the worktree
// into a closed directory of its own (worktree_parent.go).
func (s *Service) createWorktreeWithParent(ctx context.Context, repository, workerID string, chosen worktreeBase, closedParent bool) (*Worktree, error) {
	queryCtx, cancelQueries := context.WithTimeout(ctx, 15*time.Second)
	defer cancelQueries()

	baseRef, base := chosen.Ref, chosen.Commit
	if base == "" {
		var err error
		baseRef, err = symbolicHead(queryCtx, repository)
		if err != nil {
			return nil, err
		}
		baseRevision := "HEAD"
		if baseRef != "" {
			baseRevision = baseRef
		}
		base, err = gitOutput(queryCtx, repository, "rev-parse", "--verify", baseRevision+"^{commit}")
		if err != nil {
			return nil, fmt.Errorf("writing workers need a committed repository HEAD: %w", err)
		}
	}
	commonDir, err := gitOutput(queryCtx, repository, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	commonDir, err = filepath.EvalSymlinks(commonDir)
	if err != nil {
		return nil, err
	}

	stateDir, err := filepath.EvalSymlinks(s.stateDir)
	if err != nil {
		return nil, err
	}
	root := filepath.Join(stateDir, "worktrees")
	for _, source := range []string{repository, commonDir} {
		relative, err := filepath.Rel(source, root)
		if err != nil {
			return nil, err
		}
		if relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("worktree directory %s must be outside %s", root, source)
		}
	}

	if err := os.Mkdir(root, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	info, err := os.Lstat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 {
		return nil, fmt.Errorf("worktree directory %s must be a directory with permissions 0700", root)
	}
	path, branch := workerCheckoutPath(root, workerID), workerBranch(workerID)
	tree := &Worktree{Path: path, Branch: branch, MergeBaseRef: chosen.Ref, BaseRef: baseRef, BaseCommit: base, CommonDir: commonDir}
	if closedParent {
		tree.Path = filepath.Join(path, workerID)
	}
	if err := checkNewWorktree(queryCtx, repository, tree); err != nil {
		return nil, err
	}
	cancelQueries()

	if err := os.Mkdir(path, 0700); err != nil {
		return nil, err
	}
	if closedParent {
		if err := os.Mkdir(tree.Path, 0700); err != nil {
			_ = unix.Rmdir(path)
			return nil, err
		}
	}
	if err := addWorkerWorktree(ctx, repository, tree); err != nil {
		if rollbackErr := removeIncompleteWorktree(repository, tree); rollbackErr != nil {
			err = errors.Join(err, fmt.Errorf("roll back incomplete checkout: %w", rollbackErr))
		}
		return nil, err
	}

	gitDirCtx, cancelGitDir := context.WithTimeout(ctx, 15*time.Second)
	defer cancelGitDir()
	tree.GitDir, err = gitOutput(gitDirCtx, tree.Path, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return nil, errors.Join(err, rollbackNewWorktree(repository, tree))
	}
	if err := os.WriteFile(filepath.Join(tree.GitDir, worktreeOwnerFile), []byte(workerID), 0600); err != nil {
		return nil, errors.Join(err, rollbackNewWorktree(repository, tree))
	}
	if closedParent {
		if err := os.Chmod(filepath.Dir(tree.Path), 0500); err != nil {
			return nil, errors.Join(err, rollbackNewWorktree(repository, tree))
		}
	}

	return tree, nil
}

func symbolicHead(ctx context.Context, checkout string) (string, error) {
	ref, err := gitOutput(ctx, checkout, "symbolic-ref", "--quiet", "HEAD")
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", nil
	}
	return ref, err
}

// workerBranch names the branch the orchestrator creates for a writing worker.
func workerBranch(workerID string) string {
	return "better-orchestrator/" + workerID
}

// workerCheckoutPath is where the orchestrator creates a writing worker's
// checkout inside the worktree root.
func workerCheckoutPath(root, workerID string) string {
	return filepath.Join(root, workerID)
}

func rollbackNewWorktree(repository string, tree *Worktree) error {
	if tree.BaseCommit == "" {
		return fmt.Errorf("branch %s has commits of its own; keeping its checkout %s", tree.Branch, tree.Path)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err := removeWorktreeAt(tree.Path, func() error {
		if err := checkRemovalContent(ctx, tree, tree.BaseCommit); err != nil {
			return err
		}
		_, err := gitOutput(ctx, repository, "worktree", "remove", tree.Path)
		return err
	})
	if err != nil {
		return err
	}
	return deleteStartBranch(ctx, repository, tree)
}

// deleteStartBranch deletes the branch of a start whose checkout is gone,
// but only while it still points at the commit the start created it from.
// A branch that is already gone, or that moved, counts as done; a moved
// branch carries commits that are not the orchestrator's to delete.
func deleteStartBranch(ctx context.Context, repository string, tree *Worktree) error {
	if tree.BaseCommit == "" {
		return nil
	}
	if _, err := os.Stat(repository); errors.Is(err, os.ErrNotExist) {
		return nil
	}

	tip, err := gitOutput(ctx, repository, "rev-parse", "--verify", "--quiet", "refs/heads/"+tree.Branch)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return nil
	}
	if err != nil {
		return err
	}
	if tip != tree.BaseCommit {
		return nil
	}

	_, err = gitOutput(ctx, repository, "update-ref", "--no-deref", "-d", "refs/heads/"+tree.Branch, tree.BaseCommit)
	return err
}

func gitOutput(ctx context.Context, checkout string, args ...string) (string, error) {
	return readGitOutput(gitCommand(ctx, checkout, args...), checkout, args)
}

func readGitOutput(command *exec.Cmd, checkout string, args []string) (string, error) {
	output, err := command.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			return "", fmt.Errorf("git %s in %s: %w: %s", strings.Join(args, " "), checkout, err, strings.TrimSpace(string(exit.Stderr)))
		}
		return "", fmt.Errorf("git %s in %s: %w", strings.Join(args, " "), checkout, err)
	}
	return strings.TrimSuffix(string(output), "\n"), nil
}

func gitCommand(ctx context.Context, checkout string, args ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, "git", append([]string{"-c", "core.hooksPath=" + os.DevNull, "-C", checkout}, args...)...)
	command.WaitDelay = time.Second
	for _, entry := range command.Environ() {
		if !strings.HasPrefix(entry, "GIT_") {
			command.Env = append(command.Env, entry)
		}
	}
	return command
}

// leftoverStartWorktree finds the checkout a failed or interrupted start left
// behind. A recorded checkout is used as recorded. Without a record, a crash
// between `git worktree add` and persisting the checkout leaves only the
// directory <state>/worktrees/<id> and the branch better-orchestrator/<id>;
// the checkout is rebuilt from it only when its Git registration and ownership
// file say the orchestrator created it for this worker.
//
// A nil tree without an error means that nothing is left: no record and no
// directory. With an error the directory at the expected place stays. It says
// either why the directory cannot be proven to be the orchestrator's own and
// how to check it, or that the check could not run and is repeated.
func (s *Service) leftoverStartWorktree(w Worker) (*Worktree, error) {
	if w.Worktree != nil {
		return w.Worktree, nil
	}
	if w.Role != writing {
		return nil, nil
	}

	root, err := s.worktreeRoot()
	if err != nil {
		return nil, err
	}
	directory := workerCheckoutPath(root, w.ID)
	tree, err := s.unrecordedCheckout(w, directory)
	var missing missingProof
	switch {
	case errors.As(err, &missing):
		return nil, fmt.Errorf("keeping %s, which cannot be proven to be the checkout of worker %s: %w. "+
			"Check it and `git -C %s worktree list` before you remove it by hand", directory, w.ID, err, w.Repository)
	case err != nil:
		// A timeout, a shutdown, a Git or a file error proves nothing either
		// way: the checkout may well be the worker's own.
		return nil, fmt.Errorf("could not check %s, the directory of worker %s: %w. "+
			"Do not remove it by hand; the next start checks it again", directory, w.ID, err)
	}

	return tree, nil
}

// missingProof is a finding that a directory is not the checkout of a worker,
// as opposed to a check of it that could not run.
type missingProof string

func (p missingProof) Error() string { return string(p) }

// unrecordedCheckout rebuilds the checkout of w from what Git and the
// ownership file say. It is directory itself or, for a runtime that closes the
// parent, lies inside it.
//
// The base commit of a rebuilt checkout is unknown. It is set to the branch
// tip only when another ref also contains that tip, so the branch carries no
// commits of its own; otherwise it stays empty, and the rollback keeps the
// checkout and its branch.
func (s *Service) unrecordedCheckout(w Worker, directory string) (*Worktree, error) {
	ctx, cancel := context.WithTimeout(s.context, cleanupTimeout)
	defer cancel()

	path := directory
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		// Do not follow a replacement link.
		return nil, missingProof("it is not a directory")
	}
	if s.closesWorktreeParent(w.Runtime) {
		// An empty parent alone has no ownership evidence. Do not remove a
		// directory by its expected name.
		path = filepath.Join(path, w.ID)
		info, err = os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil, missingProof("it holds no checkout")
		}
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, missingProof(path + " is not a directory")
		}
	}
	// Git would search the directories above one without a registration.
	registration, err := os.Lstat(filepath.Join(path, ".git"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, missingProof("it has no Git registration")
	}
	if err != nil {
		return nil, err
	}
	if !registration.Mode().IsRegular() {
		return nil, missingProof("its .git is not the file of a linked worktree")
	}

	tree := &Worktree{Path: path, Branch: workerBranch(w.ID), Restored: true}
	ref, err := symbolicHead(ctx, path)
	if err != nil {
		return nil, err
	}
	if ref != "refs/heads/"+tree.Branch {
		return nil, missingProof("it does not have the branch " + tree.Branch + " checked out")
	}
	tip, err := gitOutput(ctx, path, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return nil, err
	}
	if tree.GitDir, err = gitOutput(ctx, path, "rev-parse", "--absolute-git-dir"); err != nil {
		return nil, err
	}
	commonDir, err := gitOutput(ctx, path, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	if tree.CommonDir, err = filepath.EvalSymlinks(commonDir); err != nil {
		return nil, err
	}
	if err := verifyWorktree(ctx, tree, w.ID); err != nil {
		return nil, err
	}
	if sharedTip(ctx, path, tip, tree.Branch) {
		tree.BaseCommit = tip
	}

	return tree, nil
}

// sharedTip reports whether a ref other than the given branch contains the
// commit, so deleting the branch loses no commit.
func sharedTip(ctx context.Context, checkout, commit, branch string) bool {
	refs, err := gitOutput(ctx, checkout, "for-each-ref", "--format=%(refname)", "--contains", commit)
	if err != nil {
		return false
	}

	for _, ref := range strings.Split(refs, "\n") {
		if ref != "" && ref != "refs/heads/"+branch {
			return true
		}
	}
	return false
}

func (s *Service) worktreeRoot() (string, error) {
	stateDir, err := filepath.EvalSymlinks(s.stateDir)
	if err != nil {
		return "", err
	}

	return filepath.Join(stateDir, "worktrees"), nil
}

// rollBackStart removes the checkout and branch of a start that did not
// complete, and records the checkout on the worker so a failed removal is
// retried after the next restart. It only touches the directory
// <state>/worktrees/<id> and the branch better-orchestrator/<id>, never forces
// the removal, and keeps a checkout that has changes (git refuses), one it
// cannot prove to be its own, or one whose branch has commits of its own. A
// checkout that is already gone counts as removed once its branch is deleted
// or has moved on, and a start that left nothing behind counts as removed as
// well.
func (s *Service) rollBackStart(w *Worker) error {
	tree, err := s.leftoverStartWorktree(*w)
	if err != nil {
		return err
	}
	if tree == nil {
		w.WorktreeRemoved = true
		return nil
	}

	root, err := s.worktreeRoot()
	if err != nil {
		return err
	}
	path := tree.Path
	if parent := ownWorktreeParent(path); parent != "" {
		path = parent
	}
	if path != workerCheckoutPath(root, w.ID) || tree.Branch != workerBranch(w.ID) {
		return fmt.Errorf("checkout %s is not the one created for worker %s", tree.Path, w.ID)
	}

	w.Worktree = tree
	if err := s.endLeftoversOf(*w); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(s.context, cleanupTimeout)
	defer cancel()

	err = verifyWorktree(ctx, tree, w.ID)
	switch {
	case err == nil:
		err = rollbackNewWorktree(w.Repository, tree)
	case errors.Is(err, os.ErrNotExist):
		if !worktreeWasRemoved(tree) {
			return fmt.Errorf("cannot verify the checkout or its registration: %w. Save local work and inspect git worktree list before retrying cleanup", err)
		}
		// The checkout went earlier; a branch deletion that failed then is
		// retried here.
		err = deleteStartBranch(ctx, w.Repository, tree)
	}
	w.WorktreeRemoved = err == nil

	return err
}
