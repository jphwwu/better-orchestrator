package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// PrivateDir is a private directory of the host sandbox (TempDir,
// CacheDir), pinned to the directory Better Orchestrator created for it.
// The sandbox may write below it, so a run refuses it once its path leads
// anywhere else: through a link, or to another directory put in its place.
type PrivateDir struct {
	path string
	info os.FileInfo
}

// NewPrivateDir creates the directory path, which must not exist yet,
// readable only by the user, and pins it.
func NewPrivateDir(path string) (PrivateDir, error) {
	if !filepath.IsAbs(path) {
		return PrivateDir{}, errors.New("a private directory needs an absolute path")
	}
	if err := os.Mkdir(path, 0700); err != nil {
		return PrivateDir{}, err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return PrivateDir{}, err
	}
	info, err := ownDirectory(resolved)
	if err != nil {
		return PrivateDir{}, err
	}
	return PrivateDir{path: resolved, info: info}, nil
}

// Path is the directory's path with symbolic links resolved, or "" for the
// zero PrivateDir.
func (d PrivateDir) Path() string {
	return d.path
}

// verify checks that the path still leads, without a link, to the pinned
// directory of the user.
func (d PrivateDir) verify() error {
	if d.info == nil {
		return errors.New("the directory was not created as a private directory")
	}
	if resolved, err := filepath.EvalSymlinks(d.path); err != nil || resolved != d.path {
		return errors.New("its path now leads through a link")
	}
	info, err := ownDirectory(d.path)
	if err != nil {
		return err
	}
	if !os.SameFile(info, d.info) {
		return errors.New("another directory took its place")
	}
	return nil
}

// ownDirectory returns the information of path, which must be a directory
// of the current user and not a link.
func ownDirectory(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", path)
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || int(stat.Uid) != os.Getuid() {
		return nil, fmt.Errorf("%s does not belong to the user", path)
	}
	return info, nil
}

// MakeDirectoryIn makes the private directory name in the directory open as
// parent. A runtime closes its own directory for writing (mode 0500) while it
// runs, and the marker directories in it can still go: macOS removes an empty
// directory from /tmp after three days. Such a parent of this user is opened
// for the moment of the making only and closed again. Working on the open
// parent, nothing is made through a link put in its place.
func MakeDirectoryIn(parent int, name string) (err error) {
	var info unix.Stat_t
	if err := unix.Fstat(parent, &info); err != nil {
		return err
	}
	if info.Mode&0o777 == 0o500 && int(info.Uid) == os.Getuid() {
		if err := unix.Fchmod(parent, 0o700); err != nil {
			return err
		}
		defer func() {
			if closeErr := unix.Fchmod(parent, 0o500); closeErr != nil {
				err = errors.Join(err, fmt.Errorf("close the directory again: %w", closeErr))
			}
		}()
	}
	return unix.Mkdirat(parent, name, 0o700)
}

// makeMissingDirectory makes path as MakeDirectoryIn does when it is absent.
// What is there already is left for the caller to judge.
func makeMissingDirectory(path string) error {
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	parent, err := unix.Open(filepath.Dir(path), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(parent)
	if err := MakeDirectoryIn(parent, filepath.Base(path)); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}
