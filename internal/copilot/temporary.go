package copilot

import (
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// temporaryDirectory is the TMPDIR of one Copilot process. It does not lie in
// the worker's home, because a JVM binds its attach socket there and a Unix
// socket's path must be short (sandbox.MaxHostTempPath); Mockito's inline
// mocks need that socket. root holds it and the Maven settings copy, and is
// closed for writing while Copilot runs, for the same reason as the directory
// of the privateFiles.
type temporaryDirectory struct {
	root string
	dir  sandbox.PrivateDir
}

// temporaryParent is the directory of the temporary directories. The user's
// own one on macOS has too long a path.
func temporaryParent() string {
	if goruntime.GOOS == "darwin" {
		return "/private/tmp"
	}
	return os.TempDir()
}

func newTemporaryDirectory() (temporaryDirectory, error) {
	root, err := os.MkdirTemp(temporaryParent(), sandbox.RuntimeDirectoryPrefix+"copilot-")
	if err != nil {
		return temporaryDirectory{}, fmt.Errorf("create the temporary directory of the Copilot CLI worker: %w", err)
	}
	t := temporaryDirectory{root: root}
	t.dir, err = sandbox.NewPrivateDir(filepath.Join(root, "tmp"))
	if err == nil && len(t.dir.Path()) > sandbox.MaxHostTempPath && goruntime.GOOS == "darwin" {
		err = fmt.Errorf("%s leaves no room for a JVM's attach socket", t.dir.Path())
	}
	if err != nil {
		t.remove()
		return temporaryDirectory{}, fmt.Errorf("create the temporary directory of the Copilot CLI worker: %w", err)
	}
	return t, nil
}

// close keeps every command from replacing what root holds.
func (t temporaryDirectory) close() error { return os.Chmod(t.root, 0o500) }

// remove deletes the directory once no Copilot uses it.
func (t temporaryDirectory) remove() { removeTemporary(t.root) }

// removeTemporary deletes a directory newTemporaryDirectory created. It
// follows no link.
func removeTemporary(root string) {
	if info, err := os.Lstat(root); err != nil || !info.IsDir() {
		return
	}
	_ = os.Chmod(root, 0o700)
	_ = os.RemoveAll(root)
}
