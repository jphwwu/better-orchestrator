package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/processgroup"
)

const worktreeAddTimeout = 10 * time.Minute

// Check both names before Git can create either. A locked registration can
// exist even when its checkout directory is missing.
func checkNewWorktree(ctx context.Context, repository string, tree *Worktree) error {
	registered, err := worktreeRegisteredAt(ctx, repository, tree.Path)
	if err != nil {
		return err
	}
	if registered {
		return fmt.Errorf("a Git worktree is already registered at %s", tree.Path)
	}

	_, err = gitOutput(ctx, repository, "show-ref", "--verify", "--quiet", "refs/heads/"+tree.Branch)
	var exit *exec.ExitError
	switch {
	case err == nil:
		return fmt.Errorf("branch %s already exists", tree.Branch)
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return nil
	default:
		return err
	}
}

func worktreeRegisteredAt(ctx context.Context, repository, path string) (bool, error) {
	entries, err := gitOutput(ctx, repository, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return false, err
	}
	return slices.Contains(strings.Split(entries, "\x00"), "worktree "+path), nil
}

func addWorkerWorktree(ctx context.Context, repository string, tree *Worktree) error {
	ctx, cancel := context.WithTimeout(ctx, worktreeAddTimeout)
	defer cancel()

	args := []string{"worktree", "add", "--no-track", "-b", tree.Branch, tree.Path, tree.BaseCommit}
	command := gitCommand(ctx, repository, args...)
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error { return processgroup.Kill(command.Process.Pid) }
	_, err := readGitOutput(command, repository, args)
	if err != nil && ctx.Err() != nil {
		if errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
			return errors.New("Creating the worktree took too long.")
		}
		return ctx.Err()
	}
	return err
}

// Only the add that reserved this path can force its removal. Later rollback
// of a recorded or restored worktree uses the regular, non-forcing cleanup.
func removeIncompleteWorktree(repository string, tree *Worktree) error {
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()

	err := removeWorktreeAt(tree.Path, func() error {
		registered, err := worktreeRegisteredAt(ctx, repository, tree.Path)
		if err != nil {
			return err
		}
		if registered {
			_, err := gitOutput(ctx, repository, "worktree", "remove", "--force", "--force", tree.Path)
			return err
		}
		return os.RemoveAll(tree.Path)
	})
	if err != nil {
		return err
	}
	return deleteStartBranch(ctx, repository, tree)
}
