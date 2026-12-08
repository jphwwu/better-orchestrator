package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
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
