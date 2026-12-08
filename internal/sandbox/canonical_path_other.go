//go:build !darwin

package sandbox

import "path/filepath"

// filesystemPath returns an existing path with its links resolved. Only
// macOS runs the sandbox profiles that use it.
func filesystemPath(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}
