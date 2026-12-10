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
	HostAccess
}

// HostAccess is what a worker's commands in the host sandbox may use
// outside the worktree and the private directories.
type HostAccess struct {
	// CommonGitDir is the repository's shared Git directory, readable but
	// not writable in the host sandbox. It may be empty.
	CommonGitDir string
	// ReadPaths are the worker's read paths, readable but not writable in
	// the host sandbox.
	ReadPaths []string
	// StateDirectories are the service's state directories, which no
	// dependency cache the host sandbox reads may lead into.
	StateDirectories []string
	// EnvFile and LocalhostPorts are the worker's env file and localhost
	// ports for its commands in the host sandbox (HostCommand).
	EnvFile        string
	LocalhostPorts []int
}

// RuntimeDirectoryPrefix starts the name of every directory the runtimes
// create for their workers in a temporary directory: runtime, renewal and
// host sandbox directories (better-orchestrator-claude-…,
// better-orchestrator-opencode-host-…, better-orchestrator-codex-…). The
// service refuses read paths inside them.
const RuntimeDirectoryPrefix = "better-orchestrator-"

// unixSocketPathSize is the size of sun_path in macOS's sockaddr_un, the
// terminating NUL included. A Unix socket's path must be shorter.
const unixSocketPathSize = 104

// longestAttachSocket is the longest name a JVM binds in its temporary
// directory for the attach API (jvmAttachRules): ".java_pid<pid>.tmp" with a
// five-digit pid, the most macOS hands out.
const longestAttachSocket = "/.java_pid99999.tmp"

// MaxHostTempPath is the longest private temporary directory a JVM in the
// host sandbox can bind its attach socket in. With a longer one, HotSpot
// skips the socket without a message, and the attaching process, such as
// the one Mockito's inline mock maker starts through Byte Buddy, waits until
// it times out.
const MaxHostTempPath = unixSocketPathSize - 1 - len(longestAttachSocket)

// NewHostDirs creates Root with a random name starting with prefix in
// parent, and Temp and Cache below it. It refuses a parent and prefix that
// could make Temp longer than MaxHostTempPath.
func NewHostDirs(parent, prefix string) (HostDirs, error) {
	if resolved, err := filepath.EvalSymlinks(parent); err == nil {
		parent = resolved
	}
	// os.MkdirTemp appends a random uint32, at most ten digits.
	if longest := len(filepath.Join(parent, prefix+"4294967295", "tmp")); longest > MaxHostTempPath {
		return HostDirs{}, fmt.Errorf("create the host sandbox directories: a private temporary directory in %s could have %d bytes, more than the %d that leave room for a JVM's attach socket", parent, longest, MaxHostTempPath)
	}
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
		ReadPaths: slices.Clone(d.ReadPaths), StateDirectories: slices.Clone(d.StateDirectories),
		EnvFile: d.EnvFile, LocalhostPorts: slices.Clone(d.LocalhostPorts),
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
