package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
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
//
// While the parent is open, a command of the worker could rename what it
// holds and put another directory in its place. So the identities of its
// entries are taken before the opening and compared after the closing; any
// change but the new directory is refused, and the parent stays closed.
func MakeDirectoryIn(parent int, name string) error {
	var info unix.Stat_t
	if err := unix.Fstat(parent, &info); err != nil {
		return err
	}
	if info.Mode&0o777 != 0o500 || int(info.Uid) != os.Getuid() {
		return unix.Mkdirat(parent, name, 0o700)
	}

	before, err := entryIdentities(parent)
	if err != nil {
		return err
	}
	if err := unix.Fchmod(parent, 0o700); err != nil {
		return err
	}
	whileOpen()
	makeErr := unix.Mkdirat(parent, name, 0o700)
	if makeErr == nil {
		// One that cannot be identified keeps the zero identity, which no
		// entry has, and is refused below.
		before[name], _ = entryIdentity(parent, name)
	}
	if err := unix.Fchmod(parent, 0o500); err != nil {
		return errors.Join(makeErr, fmt.Errorf("close the directory again: %w", err))
	}

	after, err := entryIdentities(parent)
	if err != nil {
		return errors.Join(makeErr, err)
	}
	if !maps.Equal(before, after) {
		// Not wrapped: a caller that accepts an existing directory must not
		// take this for one.
		return fmt.Errorf("the closed directory changed while it was open for the making; it stays closed (making: %v)", makeErr)
	}
	return makeErr
}

// whileOpen lets tests act while a closed parent is open.
var whileOpen = func() {}

// fileIdentity is the device and inode of a file.
type fileIdentity struct {
	dev, ino uint64
}

// entryIdentities returns the identity of every entry of the open directory,
// links not followed.
func entryIdentities(dir int) (map[string]fileIdentity, error) {
	listed, err := unix.Openat(dir, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(listed), ".")
	names, err := file.Readdirnames(-1)
	_ = file.Close()
	if err != nil {
		return nil, err
	}

	identities := make(map[string]fileIdentity, len(names))
	for _, name := range names {
		if identities[name], err = entryIdentity(dir, name); err != nil {
			return nil, err
		}
	}
	return identities, nil
}

func entryIdentity(dir int, name string) (fileIdentity, error) {
	var stat unix.Stat_t
	if err := unix.Fstatat(dir, name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return fileIdentity{}, err
	}
	return fileIdentity{dev: uint64(stat.Dev), ino: stat.Ino}, nil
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
