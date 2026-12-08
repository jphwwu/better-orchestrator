package sandboxtest

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// HostTempDir returns a new directory for the test, with symbolic links
// resolved, outside the user's temporary directory: the host sandbox hides
// that directory, and t.TempDir lies in it. The directory is removed when
// the test ends, also if a command left read-only directories in it. The
// name is short, so host sandbox directories with a worker's prefix still
// fit in it (sandbox.MaxHostTempPath).
func HostTempDir(t testing.TB) string {
	t.Helper()
	dir, err := os.MkdirTemp("/private/tmp", "bo-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				_ = os.Chmod(path, 0700)
			}
			return nil
		})
		_ = os.RemoveAll(dir)
	})
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}
