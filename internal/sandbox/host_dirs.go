package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// HostDirs are what a writing worker's commands in the host sandbox get
// besides the worktree (ADR 0009). Root is created next to the worker's
// runtime directory and holds Temp and Cache, the private temporary and
// cache directories. Both are pinned (PrivateDir), so a run refuses them
// once they were replaced. The runtime places Root where its own sandbox
// cannot write, so neither a command nor the runtime can swap one of them
// for a link; the host sandbox can write Temp and Cache, never replace them.
type HostDirs struct {
	Root        string
	Temp, Cache PrivateDir
	// CommonGitDir is the repository's shared Git directory, readable but
	// not writable in the host sandbox. It may be empty.
	CommonGitDir string
	// ReadPaths are the worker's read paths, readable but not writable in
	// the host sandbox.
	ReadPaths []string
}

// RuntimeDirectoryPrefix starts the name of every directory the runtimes
// create for their workers in a temporary directory: runtime, renewal and
// host sandbox directories (better-orchestrator-claude-…,
// better-orchestrator-opencode-host-…, better-orchestrator-codex-…). The
// service refuses read paths inside them.
const RuntimeDirectoryPrefix = "better-orchestrator-"

// NewHostDirs creates Root with a random name starting with prefix in
// parent, and Temp and Cache below it.
func NewHostDirs(parent, prefix string) (HostDirs, error) {
	root, err := os.MkdirTemp(parent, prefix)
	if err != nil {
		return HostDirs{}, fmt.Errorf("create the host sandbox directories: %w", err)
	}
	dirs := HostDirs{Root: root}
	if dirs.Temp, err = NewPrivateDir(filepath.Join(root, "tmp")); err == nil {
		dirs.Cache, err = NewPrivateDir(filepath.Join(root, "cache"))
	}
	if err != nil {
		_ = os.RemoveAll(root)
		return HostDirs{}, fmt.Errorf("create the host sandbox directories: %w", err)
	}
	return dirs, nil
}

// Command is command for the host sandbox in worktree with these
// directories.
func (d HostDirs) Command(command, worktree string) HostCommand {
	return HostCommand{
		Command: command, Worktree: worktree, TempDir: d.Temp, CacheDir: d.Cache, CommonGitDir: d.CommonGitDir,
		ReadPaths: slices.Clone(d.ReadPaths),
	}
}

// Remove removes Root and everything below it.
func (d HostDirs) Remove() {
	if d.Root != "" {
		_ = os.RemoveAll(d.Root)
	}
}

// ExpressiblePath reports whether a sandbox profile can name path: an
// absolute path of the characters SBPL strings take without escapes.
func ExpressiblePath(path string) bool {
	return safePath.MatchString(path)
}
