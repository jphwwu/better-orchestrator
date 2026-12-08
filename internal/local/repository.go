package local

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// RepositoryScope identifies one Git repository across its main checkout and
// all linked worktrees, so the TUI can show only that repository's workers.
type RepositoryScope struct {
	// CommonDir is the shared Git directory of the repository.
	CommonDir string
	// Name is the directory name of the main checkout, shown in the TUI header.
	Name string
}

// ResolveRepositoryScope identifies the repository that contains path.
func ResolveRepositoryScope(path string) (RepositoryScope, error) {
	commonDir, err := gitCommonDir(path)
	if err != nil {
		return RepositoryScope{}, err
	}
	name := filepath.Base(commonDir)
	if name == ".git" {
		name = filepath.Base(filepath.Dir(commonDir))
	}
	return RepositoryScope{CommonDir: commonDir, Name: strings.TrimSuffix(name, ".git")}, nil
}

// Contains reports whether the worker belongs to the repository: its
// repository path or its recorded worktree is a checkout of it.
func (s RepositoryScope) Contains(worker core.Worker) bool {
	if worker.Worktree != nil && worker.Worktree.CommonDir != "" && sameDirectory(worker.Worktree.CommonDir, s.CommonDir) {
		return true
	}
	commonDir, err := cachedCommonDir(worker.Repository)
	return err == nil && commonDir == s.CommonDir
}

// ContainsDirectory reports whether dir lies in a checkout of the repository,
// such as the working directory of a Claude session.
func (s RepositoryScope) ContainsDirectory(dir string) bool {
	if dir == "" {
		return false
	}
	commonDir, err := cachedCommonDir(dir)
	return err == nil && commonDir == s.CommonDir
}

// RepositoryRoot returns the top-level directory of the checkout that
// contains path, or an empty string when path is not inside a Git checkout.
func RepositoryRoot(path string) string {
	root, err := git(path, "rev-parse", "--show-toplevel")
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		return resolved
	}
	return root
}

func sameDirectory(a, b string) bool {
	if resolved, err := filepath.EvalSymlinks(a); err == nil {
		a = resolved
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

type commonDirResult struct {
	dir     string
	err     error
	checked time.Time
}

// failureTTL is how long a failed lookup is remembered, so a path that is
// not a repository yet is retried later without running Git on every refresh.
const failureTTL = 30 * time.Second

var commonDirCache sync.Map

// cachedCommonDir resolves a worker's repository path once. A repository's
// common directory does not change while the TUI runs, and a path that is not
// a repository stays unmatched for failureTTL.
func cachedCommonDir(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	if cached, ok := commonDirCache.Load(path); ok {
		result := cached.(commonDirResult)
		if result.err == nil || time.Since(result.checked) < failureTTL {
			return result.dir, result.err
		}
	}
	dir, err := gitCommonDir(path)
	commonDirCache.Store(path, commonDirResult{dir: dir, err: err, checked: time.Now()})
	return dir, err
}

func gitCommonDir(path string) (string, error) {
	dir, err := git(path, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	return filepath.Clean(dir), nil
}

func git(path string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "git", append([]string{"-C", path}, args...)...).Output()
	return strings.TrimSuffix(string(output), "\n"), err
}
