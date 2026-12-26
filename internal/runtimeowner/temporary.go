package runtimeowner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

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
	if err != nil {
		return err
	}
	if id != d.ID {
		return fmt.Errorf("%s was replaced; compare its identity and inspect its contents before removing it", d.Path)
	}
	info, err := os.Lstat(d.Path)
	if err != nil {
		return err
	}
	if mode := info.Mode().Perm(); mode != 0o500 && mode != 0o700 {
		return fmt.Errorf("%s is no longer private (permissions %04o)", d.Path, mode)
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
		return fmt.Errorf("%s changed during cleanup", d.Path)
	}
	if err := d.check(); err != nil {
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
			return nil, fmt.Errorf("%s may contain Git work; inspect the repository before cleaning up", directory)
		}
	}
	if repo := sandbox.NestedRepository(directory); repo != "" {
		return nil, fmt.Errorf("%s may contain Git work; inspect the repository before cleaning up", repo)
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
			return fmt.Errorf("%s contains a mounted directory at %s", directory, path)
		}
		directories = append(directories, path)
		return nil
	})
	return directories, err
}

// Use the system binary and require an unambiguous answer. lsof returns one
// with no output when a selection matched no open files.
var checkTemporaryAccess = func(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	binary := "/usr/sbin/lsof"
	if runtime.GOOS == "linux" {
		binary = "/usr/bin/lsof"
	}
	var diagnostics bytes.Buffer
	command := exec.CommandContext(ctx, binary, "-nP", "-F", "p", "+D", path)
	command.Stderr = &diagnostics
	output, err := command.Output()
	if len(output) != 0 {
		return fmt.Errorf("%s is in use; inspect it with lsof +D %q", path, path)
	}
	var exit *exec.ExitError
	if ctx.Err() == nil && diagnostics.Len() == 0 && errors.As(err, &exit) && exit.ExitCode() == 1 {
		return nil
	}
	return fmt.Errorf("could not rule out open files in %s; inspect it with lsof +D %q (%v %s)", path, path, err, strings.TrimSpace(diagnostics.String()))
}
