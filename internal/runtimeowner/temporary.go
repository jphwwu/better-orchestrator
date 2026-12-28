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
	// Collect's errors go to the service log. Record operations can expose
	// paths and untrusted file names, so report only the action and attempt.
	if errors.Is(listErr, ErrForeignFiles) {
		return fmt.Errorf("%w: inspect unexpected files among the worker's ownership records before retrying cleanup", ErrForeignFiles)
	}
	if listErr != nil {
		return errors.New("cannot list ownership records; check directory access and let cleanup retry")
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
		return fmt.Errorf("keep the private directory of attempt %s: check the ownership record's permissions, contents and version before retrying cleanup", id)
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
		return fmt.Errorf("cannot remove the retired ownership record of attempt %s; check directory access", id)
	}
	if err := syncDirectory(dir); err != nil {
		return fmt.Errorf("could not sync the ownership record directory after removing attempt %s", id)
	}
	return nil
}

func removeTemporary(ctx context.Context, d Temporary) error {
	if err := d.check(); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	before, err := inspectTemporary(d.Path)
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
	after, err := inspectTemporary(d.Path)
	if err != nil {
		return err
	}
	if !slices.Equal(before, after) {
		return errors.New("directory tree changed during cleanup; let cleanup retry")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, entry := range after {
		if !entry.directory {
			continue
		}
		if err := root.Chmod(entry.path, 0o700); err != nil {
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

// lsof examines a set of file identities. A matching directory name
// alone cannot establish that the same entries were checked.
type temporaryEntry struct {
	path          string
	device, inode uint64
	directory     bool
}

func inspectTemporary(directory string) ([]temporaryEntry, error) {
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
	var entries []temporaryEntry
	device := info.Sys().(*syscall.Stat_t).Dev
	err = fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := root.Lstat(path)
		if err != nil {
			return err
		}
		if entry.IsDir() != info.IsDir() {
			return errors.New("entry type changed during inspection; let cleanup retry")
		}
		stat := info.Sys().(*syscall.Stat_t)
		if stat.Dev != device {
			return errors.New("private directory contains a mount; check the mount before retrying")
		}
		entries = append(entries, temporaryEntry{path: path, device: uint64(stat.Dev), inode: uint64(stat.Ino), directory: info.IsDir()})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if sandbox.NestedRepository(directory) != "" {
		return nil, errors.New("private directory may contain Git work; inspect the repository before cleaning up")
	}
	return entries, nil
}
