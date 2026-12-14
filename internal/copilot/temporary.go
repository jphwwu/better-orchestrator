package copilot

import (
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	goruntime "runtime"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

var testTemporaryParent atomic.Pointer[string]

// SetTemporaryParentForTest lets a fake that runs no JVM use a test-owned
// directory when /private/tmp is outside the test's writable roots.
func SetTemporaryParentForTest(t testing.TB) {
	t.Helper()
	if !testing.Testing() {
		panic("copilot: only tests can set the process temporary directory")
	}
	parent := t.TempDir()
	previous := testTemporaryParent.Swap(&parent)
	t.Cleanup(func() { testTemporaryParent.Store(previous) })
}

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
	parent := temporaryParent()
	testParent := testTemporaryParent.Load()
	if testParent != nil {
		parent = *testParent
	}
	root, err := os.MkdirTemp(parent, sandbox.RuntimeDirectoryPrefix+"copilot-")
	if err != nil {
		return temporaryDirectory{}, fmt.Errorf("create the temporary directory of the Copilot CLI worker: %w", err)
	}
	t := temporaryDirectory{root: root}
	t.dir, err = sandbox.NewPrivateDir(filepath.Join(root, "tmp"))
	if err == nil && testParent == nil && len(t.dir.Path()) > sandbox.MaxHostTempPath && goruntime.GOOS == "darwin" {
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

// removeTemporary deletes a directory newTemporaryDirectory created.
func removeTemporary(root string) {
	if info, err := os.Lstat(root); err != nil || !info.IsDir() {
		return
	}
	if err := removeTree(root); err != nil {
		log.Printf("the temporary directory %s of a Copilot CLI worker stays: %v", root, err)
	}
}

// removeTree deletes a directory a worker wrote in, also where the worker
// closed directories of its own. It follows no link: os.Root changes nothing
// outside of the directory.
func removeTree(path string) error {
	if os.RemoveAll(path) == nil {
		return nil
	}
	if err := os.Chmod(path, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return err
	}
	_ = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		// Called before the directory is read, which this makes possible.
		if err == nil && entry.IsDir() {
			_ = root.Chmod(name, 0o700)
		}
		return nil
	})
	_ = root.Close()
	return os.RemoveAll(path)
}
