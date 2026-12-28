package runtimeowner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// Temporary identifies a private runtime directory independently of the
// sandbox markers inside it. A recreated marker is never evidence for deletion.
type Temporary struct {
	Path string `json:"path"`
	ID   string `json:"id"`
}

func validTemporary(record Record) bool {
	d := record.Temporary
	if d == nil || d.ID == "" || !filepath.IsAbs(d.Path) || filepath.Clean(d.Path) != d.Path {
		return false
	}
	var writable, protected string
	switch record.Runtime {
	case "codex":
		writable, protected = "sandbox", "escalated"
	case "copilot":
		writable, protected = "tmp", "protected"
		if runtime.GOOS != "darwin" && record.Marker == nil {
			return strings.HasPrefix(filepath.Base(d.Path), sandbox.RuntimeDirectoryPrefix+"copilot-")
		}
	default:
		return false
	}
	return strings.HasPrefix(filepath.Base(d.Path), sandbox.RuntimeDirectoryPrefix+record.Runtime+"-") &&
		record.Marker != nil && record.Marker.Writable == filepath.Join(d.Path, writable) &&
		record.Marker.Protected == filepath.Join(d.Path, protected)
}

func (d Temporary) check() error {
	id, err := identify(d.Path)
	if errors.Is(err, os.ErrNotExist) {
		return os.ErrNotExist
	}
	if err != nil {
		return errors.New("cannot verify the recorded private directory; check its ownership, access and path for links")
	}
	if id != d.ID {
		return errors.New("the private directory was replaced; compare its identity and inspect its contents before removing it")
	}
	info, err := os.Lstat(d.Path)
	if err != nil {
		return err
	}
	if mode := info.Mode().Perm(); mode != 0o500 && mode != 0o700 {
		return fmt.Errorf("directory is no longer private (permissions %04o)", mode)
	}
	return nil
}

// markEnded commits the process check before any part of the directory is
// removed. Cleanup can then resume even if some of the markers went away.
func markEnded(dir string, record Record) error {
	record.Ended = true
	return writeRecord(dir, record)
}

// ConfirmTemporary settles a recorded attempt for the runtime's own recovery.
// The runtime may open a new session or remove its home once this succeeds.
func ConfirmTemporary(ctx context.Context, dir, id, path string) error {
	if !idPattern.MatchString(id) {
		return fmt.Errorf("%q is no runtime attempt", id)
	}
	defer lockPath(recordPath(dir, id))()
	record, err := readRecord(dir, id)
	if errors.Is(err, os.ErrNotExist) {
		if _, statErr := os.Lstat(path); errors.Is(statErr, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("%s has no ownership record; inspect processes and files that use it", path)
	}
	if err != nil {
		return err
	}
	if record.Temporary == nil || record.Temporary.Path != path || record.Runtime != "copilot" {
		return fmt.Errorf("%s does not match the recorded Copilot CLI attempt %s", path, id)
	}
	return settleLocked(ctx, dir, record, false)
}

// Collect removes retired private directories for a worker whose results were
// delivered. The caller holds the service's state lock. Each record also shares
// the attempt lock with live retirement and recovery in this process.
func Collect(ctx context.Context, dir string, unused func() bool) error {
	ids, listErr := Pending(dir)
	if listErr != nil {
		return listErr
	}
	var errs []error
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return errors.Join(errors.Join(errs...), err)
		}
		if err := collect(ctx, dir, id, unused); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func collect(ctx context.Context, dir, id string, unused func() bool) error {
	path := recordPath(dir, id)
	defer lockPath(path)()
	record, err := readRecord(dir, id)
	if errors.Is(err, os.ErrNotExist) || err == nil && !record.Ended {
		return nil
	}
	if err != nil {
		return err
	}
	if !unused() {
		return nil
	}
	if err := removeTemporary(ctx, *record.Temporary); err != nil {
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			err = fmt.Errorf("check access to the recorded directory before retrying (%s: %w)", pathErr.Op, pathErr.Err)
		}
		return fmt.Errorf("keep the private directory of %s attempt %s: %w", record.Runtime, id, err)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDirectory(dir)
}

func removeTemporary(ctx context.Context, d Temporary) error {
	if err := d.check(); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	directories, err := inspectTemporary(d.Path)
	if err != nil {
		return err
	}
	// Close the inspection's directory handles before checking for access.
	if err := checkTemporaryAccess(ctx, d.Path); err != nil {
		return err
	}
	parent, err := os.OpenRoot(filepath.Dir(d.Path))
	if err != nil {
		return err
	}
	defer parent.Close()
	name := filepath.Base(d.Path)
	root, err := parent.OpenRoot(name)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Stat(".")
	if err != nil {
		return err
	}
	current, err := os.Lstat(d.Path)
	if err != nil {
		return err
	}
	if !os.SameFile(info, current) {
		return errors.New("private directory changed during cleanup")
	}
	if err := d.check(); err != nil {
		return err
	}
	// lsof +D does not cross mount points. Recheck the directory tree
	// before changing permissions, including mounts added during the scan.
	currentDirs, err := inspectTemporary(d.Path)
	if err != nil {
		return err
	}
	if !slices.Equal(directories, currentDirs) {
		return errors.New("directory tree changed during cleanup; let cleanup retry")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, path := range directories {
		if err := root.Chmod(path, 0o700); err != nil {
			return err
		}
	}
	if err := d.check(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return parent.RemoveAll(name)
}

func inspectTemporary(directory string) ([]string, error) {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	for _, name := range []string{".git", "HEAD"} {
		if _, err := root.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("private directory may contain Git work; inspect the repository before cleaning up")
		}
	}
	info, err := root.Stat(".")
	if err != nil {
		return nil, err
	}
	var directories []string
	device := info.Sys().(*syscall.Stat_t).Dev
	err = fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Sys().(*syscall.Stat_t).Dev != device {
			return errors.New("private directory contains a mounted directory; check the mount before retrying")
		}
		directories = append(directories, path)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if sandbox.NestedRepository(directory) != "" {
		return nil, errors.New("private directory may contain Git work; inspect the repository before cleaning up")
	}
	return directories, nil
}
