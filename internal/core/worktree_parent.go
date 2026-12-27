package core

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/jphwwu/better-orchestrator/internal/worker"
	"golang.org/x/sys/unix"
)

// A worktree usually lies directly in the worktree root, next to the others.
// A runtime whose sandbox cannot keep a worker from replacing its worktree
// with a link (worker.ClosedWorktreeParent) gets one directory in between,
// <root>/<worker>/<worker>, which holds nothing else and is closed for writing.
// The service opens it only to remove the worktree.

// closesWorktreeParent reports whether a writer of the runtime needs a closed
// directory around its worktree.
func (s *Service) closesWorktreeParent(name Runtime) bool {
	// A restored worker keeps its worktree when its runtime is unavailable.
	closing, ok := s.backends.Registered(worker.Runtime(name.orDefault())).(worker.ClosedWorktreeParent)
	return ok && closing.ClosesWorktreeParent()
}

// ownWorktreeParent returns the directory that holds only the worktree at
// path, or "" for a worktree directly in the worktree root.
func ownWorktreeParent(path string) string {
	if parent := filepath.Dir(path); filepath.Base(parent) == filepath.Base(path) {
		return parent
	}
	return ""
}

// worktreeRootOf is the worktree root that holds the worktree at path.
func worktreeRootOf(path string) string {
	if parent := ownWorktreeParent(path); parent != "" {
		path = parent
	}
	return filepath.Dir(path)
}

// removeWorktreeAt runs remove for the worktree at path with its own parent
// directory open, and removes that directory too once it is empty.
func removeWorktreeAt(path string, remove func() error) error {
	parent := ownWorktreeParent(path)
	if parent == "" {
		return remove()
	}
	info, err := os.Lstat(parent)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return remove()
	case err != nil:
		return err
	case !info.IsDir():
		return fmt.Errorf("%s is not the directory of a worktree", parent)
	}
	if err := os.Chmod(parent, 0o700); err != nil {
		return err
	}
	err = remove()
	if unix.Rmdir(parent) != nil {
		// The worktree is still there.
		err = errors.Join(err, os.Chmod(parent, 0o500))
	}
	return err
}

// reconcileWorktreeParent puts the directory around a worker's worktree back
// into the state a crash interrupted: closed around a worktree that is there,
// and gone when it holds nothing and the worker's record names the worktree.
// Without that record only the name ties an empty directory to the worker, so
// it stays. It also leaves a directory with anything else in it as it is.
func (s *Service) reconcileWorktreeParent(w Worker) error {
	root, err := s.worktreeRoot()
	if err != nil {
		return err
	}
	parent := ""
	switch {
	case w.Worktree != nil:
		parent = ownWorktreeParent(w.Worktree.Path)
	case w.Role == writing && s.closesWorktreeParent(w.Runtime):
		// No record: the start stopped before it wrote one, or the worker
		// handed its worktree over.
		parent = workerCheckoutPath(root, w.ID)
	}
	if parent == "" || filepath.Dir(parent) != root {
		return nil
	}

	info, err := os.Lstat(parent)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || int(owner.Uid) != os.Getuid() {
		return fmt.Errorf("%s is not a directory of the service", parent)
	}
	entries, err := os.ReadDir(parent)
	switch {
	case err != nil:
		return err
	case len(entries) == 0 && w.Worktree == nil:
		return fmt.Errorf("%s is empty and no worktree record names it; it stays", parent)
	case len(entries) == 0:
		return unix.Rmdir(parent)
	case len(entries) == 1 && entries[0].Name() == filepath.Base(parent) && entries[0].IsDir():
		return os.Chmod(parent, 0o500)
	default:
		return fmt.Errorf("%s holds more than a worktree", parent)
	}
}
