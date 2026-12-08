package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

const worktreeUseLockFile = "better-orchestrator-use.lock"

func lockSourceCheckout(ctx context.Context, path string) (*os.File, error) {
	registration := filepath.Join(path, ".git")
	before, err := os.Lstat(registration)
	if err != nil {
		return nil, fmt.Errorf("check source checkout: %w", err)
	}
	if !before.Mode().IsRegular() {
		return nil, nil
	}

	gitDir, err := gitOutput(ctx, path, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return nil, err
	}
	owner, err := os.Lstat(filepath.Join(gitDir, worktreeOwnerFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	var lock *os.File
	if owner != nil && owner.Mode().IsRegular() {
		lock, err = lockWorktreeUse(gitDir, unix.LOCK_SH, unix.O_CREAT)
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, errors.New("source checkout is being removed")
		}
		if err != nil {
			return nil, err
		}
	}

	// Git removes the registration and its lock file with the worktree.
	after, err := os.Lstat(registration)
	if err != nil || !os.SameFile(before, after) {
		if lock != nil {
			lock.Close()
		}
		return nil, errors.New("source checkout changed during worker start")
	}

	return lock, nil
}

func lockWorktreeForCleanup(tree *Worktree, create int) (*os.File, error) {
	lock, err := lockWorktreeUse(tree.GitDir, unix.LOCK_EX, create)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return nil, errors.New("Checkout is used by a worker in another session")
	}
	return lock, err
}

func lockWorktreeUse(gitDir string, mode, create int) (*os.File, error) {
	path := filepath.Join(gitDir, worktreeUseLockFile)
	fd, err := unix.Open(path, create|unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0600)
	if err != nil {
		return nil, fmt.Errorf("open checkout usage lock: %w", err)
	}

	lock := os.NewFile(uintptr(fd), path)
	info, err := lock.Stat()
	if err != nil {
		lock.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		lock.Close()
		return nil, errors.New("checkout usage lock is not a regular file")
	}
	if err := unix.Flock(fd, mode|unix.LOCK_NB); err != nil {
		lock.Close()
		return nil, err
	}

	return lock, nil
}
