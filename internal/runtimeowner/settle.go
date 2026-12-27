package runtimeowner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/jphwwu/better-orchestrator/internal/processgroup"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// Finder finds and ends the processes of one worker sandbox
// (sandbox.ProcessMarker).
type Finder interface {
	EndProcesses(keep map[int]bool) (int, error)
}

// probes are what Settle asks the system. Tests replace them.
var probes = struct {
	boot         func() string
	processStart func(pid int) (int64, error)
	groupAlive   func(group int) (bool, error)
	kill         func(group int, started int64) error
	finder       func(marker Marker) (Finder, error)
}{
	boot:         bootStamp,
	processStart: processgroup.LeaderStart,
	groupAlive:   groupAlive,
	kill: func(group int, started int64) error {
		lease, exited, err := processgroup.GuardRecordedGroup(group, started)
		if err != nil {
			// A group proven gone between the probes needs no signal.
			if alive, probeErr := groupAlive(group); probeErr == nil && !alive {
				return nil
			}
			return err
		}
		_ = lease.Close()
		<-exited
		return nil
	},
	finder: func(marker Marker) (Finder, error) {
		found, err := sandbox.NewProcessMarker(marker.Writable, marker.Protected)
		return found, err
	},
}

// groupAlive reports whether a process of the group has not exited. A probe
// that answers neither way is an error, never absence: only "no such group", or
// a group of exited processes, is.
func groupAlive(group int) (bool, error) {
	err := syscall.Kill(-group, 0)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, syscall.ESRCH):
		return false, nil
	case errors.Is(err, syscall.EPERM):
		// macOS answers EPERM for a group of an exited leader that is not
		// reaped yet. Only a look at the members tells that from a group of
		// another user.
		return processgroup.HasLiveMember(group)
	}
	return false, err
}

// bootStamp names the boot of the machine, or "" where the system does not
// tell. On macOS the start of launchd stays fixed when the wall clock is
// adjusted later.
func bootStamp() string {
	switch goruntime.GOOS {
	case "darwin":
		if started, err := processgroup.LeaderStart(1); err == nil && started > 0 {
			return strconv.FormatInt(started, 10)
		}
	case "linux":
		data, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
		return strings.TrimSpace(string(data))
	}
	return ""
}

// Settle looks at the attempt records ids of dir and removes each one only after
// it is established that nothing of the attempt runs. For each record it answers:
//
//   - ended: another boot, or the process group is gone and the sandbox has no
//     process. The record is removed.
//   - active: the process group still has the leader that started at the
//     recorded time, or a member of it, or the sandbox has a process. Settle ends
//     it, looks again, and only then removes the record. A process that only has
//     the recorded number is not ended.
//   - unknown: the record cannot be read, another running service owns it, the
//     identity was not saved, a probe failed, ending did not succeed in time, or
//     a command may run outside the sandbox that no evidence finds. The record
//     stays and Settle returns an error, so the worktree stays held. A later
//     call looks again.
//
// The service calls Settle with the IDs it found when it started, so a record
// that a later attempt of the same worker makes is not touched.
func Settle(ctx context.Context, dir string, ids []string) error {
	var errs []error
	for _, id := range ids {
		if err := settle(ctx, dir, id); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func settle(ctx context.Context, dir, id string) error { return settleAs(ctx, dir, id, false) }

// settleAs settles one record. live says that the caller is the service that
// made the attempt, after it ended the attempt's processes itself: it needs the
// evidence that nothing of the attempt runs (the group and the sandbox), but a
// command outside the sandbox is the end the session confirmed already.
func settleAs(ctx context.Context, dir, id string, live bool) error {
	if !idPattern.MatchString(id) {
		return fmt.Errorf("%q is no runtime attempt", id)
	}
	defer lockPath(recordPath(dir, id))()
	record, err := readRecord(dir, id)
	if errors.Is(err, fs.ErrNotExist) {
		// Another caller settled it first.
		return nil
	}
	if err != nil {
		return err
	}
	return settleLocked(ctx, dir, record, live)
}

func settleLocked(ctx context.Context, dir string, record Record, live bool) error {
	if record.Ended {
		return nil
	}
	if err := settleRecord(ctx, dir, record, live); err != nil {
		return fmt.Errorf("the %s runtime attempt %s: %w", record.Runtime, record.Attempt, err)
	}
	if record.Temporary != nil {
		return markEnded(dir, record)
	}
	if err := os.Remove(recordPath(dir, record.Attempt)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove the record of the %s runtime attempt %s: %w", record.Runtime, record.Attempt, err)
	}
	return syncDirectory(dir)
}

func settleRecord(ctx context.Context, dir string, record Record, live bool) error {
	if boot := probes.boot(); record.Boot != "" && boot != "" && boot != record.Boot {
		return nil
	}
	serviceDead, err := serviceEnded(record.Service)
	if err != nil {
		return err
	}
	if record.Starting && !serviceDead {
		return errors.New("the start of its process did not save the process's identity, and the service that started it still runs")
	}
	if record.Temporary != nil {
		err := record.Temporary.check()
		if errors.Is(err, os.ErrNotExist) && record.Marker != nil {
			// A temporary directory removed by the system can be missing
			// while its sandbox still runs. Pin the empty replacement we make
			// before probing the sandbox. Never adopt one that appeared there.
			id, makeErr := makeMissing(record.Temporary.Path, false)
			if makeErr != nil {
				return makeErr
			}
			record.Temporary.ID = id
			if err := writeRecord(dir, record); err != nil {
				return err
			}
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	leaderless := false
	if record.Group != 0 {
		if leaderless, err = endGroup(ctx, record); err != nil {
			return err
		}
	}
	if record.Marker != nil {
		if err := endSandbox(dir, &record); err != nil {
			return err
		}
	}
	if leaderless {
		// The group has members and no leader to compare. Nothing signaled it;
		// it counts as ended only if what the sandbox's sweep ended was all of it.
		alive, err := probes.groupAlive(record.Group)
		if err != nil {
			return fmt.Errorf("could not look for members of process group %d: %w", record.Group, err)
		}
		if alive {
			return fmt.Errorf("process group %d has members and no leader that could show it is the recorded group, and the sandbox did not find them", record.Group)
		}
	}
	if record.Outside && !live {
		return errors.New("a command may have run outside the sandbox, and nothing finds it once the runtime ended: " +
			"check the processes that use the worker's worktree, then remove the record")
	}
	return nil
}

// CurrentProcess returns the birth identity of the calling process.
func CurrentProcess() (Process, error) {
	pid := os.Getpid()
	started, err := probes.processStart(pid)
	return Process{PID: pid, Started: started}, err
}

// CurrentBoot identifies this boot, or returns an empty string when unknown.
func CurrentBoot() string { return probes.boot() }

// ProcessEnded reports whether the recorded process is gone or its number was
// reused. The caller must establish the boot separately.
func ProcessEnded(process Process) (bool, error) {
	if process.PID <= 1 || process.Started <= 0 {
		return false, errors.New("missing process identity")
	}
	started, err := probes.processStart(process.PID)
	return started != process.Started, err
}

// serviceEnded reports whether the service process that made a record is gone,
// by its number and start time together. The service that settles its own
// record (a failed start) is not gone, and the settling does not wait for it;
// another service that still runs is unknown, since it may use the record.
func serviceEnded(service Process) (bool, error) {
	started, err := probes.processStart(service.PID)
	if err != nil {
		return false, fmt.Errorf("could not tell whether the service %d that started it still runs: %w", service.PID, err)
	}
	if started == 0 || service.Started != 0 && started != service.Started {
		return true, nil
	}
	if service.PID == os.Getpid() && service.Started != 0 {
		return false, nil
	}
	return false, fmt.Errorf("the service %d that started it still runs", service.PID)
}

// endGroup ends the process group of the record when its leader is the one that
// started at the recorded time, and waits for the group to be gone. The
// identity is looked at again immediately before the signal. A group is never
// signaled by its number alone:
//
//   - A leader that started at another time is another program's. The kernel
//     does not reuse a group's number while it has a member, so the recorded
//     group had none left; the other program is no business of ours.
//   - Members without a leader may be the recorded group, or a later group of
//     the same number whose leader has exited since. Nothing tells them apart,
//     so leaderless is returned and nothing is signaled; the sandbox's own
//     evidence has to end them.
func endGroup(ctx context.Context, record Record) (leaderless bool, err error) {
	alive, err := probes.groupAlive(record.Group)
	if err != nil {
		return false, fmt.Errorf("could not look for process group %d: %w", record.Group, err)
	}
	if !alive {
		return false, nil
	}
	started, err := probes.processStart(record.Group)
	if err != nil {
		return false, fmt.Errorf("could not read when the leader of process group %d started: %w", record.Group, err)
	}
	if started == 0 {
		// Members that were signaled by their leader's end go within moments.
		return !waitGone(ctx, record.Group, leaderlessGrace), nil
	}
	if started != record.Started {
		return false, nil
	}
	// Again, as late as possible before the signal.
	if again, err := probes.processStart(record.Group); err != nil || again != started {
		return false, fmt.Errorf("process group %d changed while it was checked: %v", record.Group, err)
	}
	if err := probes.kill(record.Group, record.Started); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return false, fmt.Errorf("could not end process group %d: %w", record.Group, err)
	}
	if !waitGone(ctx, record.Group, endGroupLimit) {
		if err := ctx.Err(); err != nil {
			return false, fmt.Errorf("waiting for process group %d to end was stopped: %w", record.Group, err)
		}
		return false, fmt.Errorf("process group %d still runs", record.Group)
	}
	return false, nil
}

// leaderlessGrace is how long a group with members and no leader gets to end
// before it counts as one nothing proves to be the attempt's.
var leaderlessGrace = 2 * time.Second

// waitGone waits until the group has no live member, at most limit. A probe
// that fails or a canceled caller is no absence.
func waitGone(ctx context.Context, group int, limit time.Duration) bool {
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if alive, err := probes.groupAlive(group); err == nil && !alive {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-deadline.C:
			return false
		case <-tick.C:
		}
	}
}

// endSandbox ends the processes of the sandbox that the marker directories name
// and confirms that none is left. The kernel tells a sandbox by the names of
// the directories, so the names must be the attempt's: see checkMarker.
func endSandbox(dir string, record *Record) error {
	if err := checkMarker(dir, record); err != nil {
		return fmt.Errorf("look for the processes of the sandbox: %w", err)
	}
	found, err := probes.finder(*record.Marker)
	if err != nil {
		return fmt.Errorf("look for the processes of the sandbox: %w", err)
	}
	if _, err := found.EndProcesses(nil); err != nil {
		return fmt.Errorf("could not confirm that the sandbox has no process: %w", err)
	}
	return nil
}

// identify names the directory by its device and inode, and checks that it is
// a real directory of this user at its canonical path: no link in it or above
// it, since the kernel would answer for the path the link leads to.
func identify(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || int(owner.Uid) != os.Getuid() {
		return "", fmt.Errorf("%s is not a directory of this user", path)
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", fmt.Errorf("%q is no clean absolute path", path)
	}
	if resolved, err := filepath.EvalSymlinks(path); err != nil || resolved != path {
		return "", fmt.Errorf("%s is not a canonical path (a link lies in it or above it)", path)
	}
	return fmt.Sprintf("%d:%d", owner.Dev, owner.Ino), nil
}

// checkMarker proves that the marker names the attempt's own directories. A
// directory still there must be the one the attempt recorded. One that is gone,
// by a reboot's cleaning of the temporary directory or a runtime's cleanup guard,
// is made again, as the kernel judges a path by its name alone and an empty
// directory in its place takes nothing from it, but only when it is a runtime
// directory by its name, its parent is a canonical directory of this user, and
// nobody has put anything else in its place. The new directory is saved in the
// record, so that a retry of the settling finds it again.
//
// Protected can also have been made again by somebody else: the writers of
// OpenCode and of Claude Code share one, macOS removes it from /tmp after three
// days, and the next start or the settling of another record makes it again. Its
// identity proves nothing about a process: the kernel answers whether the sandbox
// may write that path. So an empty private runtime directory in its place is as
// good as the recorded one. Writable stays the attempt's own.
func checkMarker(dir string, record *Record) error {
	marker := record.Marker
	for _, entry := range []struct {
		path   string
		id     *string
		shared bool
	}{{marker.Writable, &marker.WritableID, false}, {marker.Protected, &marker.ProtectedID, true}} {
		id, err := identify(entry.path)
		switch {
		case err == nil && id == *entry.id:
			continue
		case err == nil && entry.shared && *entry.id != "" && withinRuntimeDirectory(entry.path) && isEmptyPrivate(entry.path):
			*entry.id = id
			if err := writeRecord(dir, *record); err != nil {
				return fmt.Errorf("save the protected directory made again: %w", err)
			}
			continue
		case err == nil:
			return fmt.Errorf("%s is not the directory the attempt recorded; it was replaced", entry.path)
		case !errors.Is(err, fs.ErrNotExist) || *entry.id == "":
			return err
		}
		if !withinRuntimeDirectory(entry.path) {
			return fmt.Errorf("%s is missing and is no directory of the runtimes", entry.path)
		}
		if id, err = makeMissing(entry.path, true); err != nil {
			return fmt.Errorf("make %s again: %w", entry.path, err)
		}
		*entry.id = id
		if err := writeRecord(dir, *record); err != nil {
			return fmt.Errorf("save the directories made again: %w", err)
		}
	}
	return nil
}

// isEmptyPrivate reports whether only this user may use dir and nothing is in it.
func isEmptyPrivate(dir string) bool {
	info, err := os.Lstat(dir)
	if err != nil || info.Mode().Perm() != 0o700 {
		return false
	}
	entries, err := os.ReadDir(dir)
	return err == nil && len(entries) == 0
}

// withinRuntimeDirectory reports whether dir is a runtime directory or lies
// directly in one: the shapes of the markers (a directory of its own, or a
// sibling pair below a runtime directory).
func withinRuntimeDirectory(dir string) bool {
	prefix := sandbox.RuntimeDirectoryPrefix
	return strings.HasPrefix(filepath.Base(dir), prefix) || strings.HasPrefix(filepath.Base(filepath.Dir(dir)), prefix)
}

// beforeMake lets tests act between the checks of a missing directory's parent
// and the making of the directory.
var beforeMake = func(string) {}

// makeMissing makes the directory dir that was absent, and returns the identity
// of the directory it made. Nothing is made through a link: the parent is
// checked first to be a canonical directory (of this user, or a sticky one such as
// the system's temporary directory), then opened without following a link, and the
// directory is made in that opened parent (mkdirat) and opened again from it, so
// the identity is the new directory's own. A directory that is there when it is
// made, whoever made it, is not taken: the directory was absent, and
// something appeared in its place. A runtime directory that is missing as the
// parent of dir is made first, once.
func makeMissing(dir string, parentMayBeMade bool) (string, error) {
	parent, name := filepath.Split(dir)
	parent = filepath.Clean(parent)
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || name == "" {
		return "", fmt.Errorf("%q is no clean absolute path", dir)
	}
	parentInfo, err := os.Lstat(parent)
	if errors.Is(err, fs.ErrNotExist) && parentMayBeMade && strings.HasPrefix(filepath.Base(parent), sandbox.RuntimeDirectoryPrefix) {
		if _, err := makeMissing(parent, false); err != nil {
			return "", err
		}
		parentInfo, err = os.Lstat(parent)
	}
	if err != nil {
		return "", err
	}
	if err := checkParent(parent, parentInfo); err != nil {
		return "", err
	}
	fd, err := unix.Open(parent, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", err
	}
	defer unix.Close(fd)
	var opened unix.Stat_t
	if err := unix.Fstat(fd, &opened); err != nil {
		return "", err
	}
	if checked := parentInfo.Sys().(*syscall.Stat_t); opened.Dev != checked.Dev || opened.Ino != checked.Ino {
		return "", fmt.Errorf("%s was replaced while it was checked", parent)
	}
	beforeMake(dir)
	// A runtime directory that a crash left closed is opened only for this.
	if err := sandbox.MakeDirectoryIn(fd, name); err != nil {
		if errors.Is(err, unix.EEXIST) {
			return "", fmt.Errorf("%s appeared where it was absent; it may have been put in its place", dir)
		}
		return "", err
	}
	child, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", err
	}
	defer unix.Close(child)
	var made unix.Stat_t
	if err := unix.Fstat(child, &made); err != nil {
		return "", err
	}
	id := fmt.Sprintf("%d:%d", made.Dev, made.Ino)
	if again, err := identify(dir); err != nil || again != id {
		return "", fmt.Errorf("%s is not the directory that was made (%v)", dir, err)
	}
	return id, nil
}

// checkParent accepts the parent of a directory to make: a canonical directory
// that is this user's, or one that is closed to renaming by others (sticky), as
// the system's temporary directory is.
func checkParent(parent string, info os.FileInfo) error {
	owner, ok := info.Sys().(*syscall.Stat_t)
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a link, not a canonical path", parent)
	}
	if !info.IsDir() || !ok {
		return fmt.Errorf("%s is not a directory", parent)
	}
	if resolved, err := filepath.EvalSymlinks(parent); err != nil || resolved != parent {
		return fmt.Errorf("%s is not a canonical path (a link lies in it or above it)", parent)
	}
	own := int(owner.Uid) == os.Getuid()
	if strings.HasPrefix(filepath.Base(parent), sandbox.RuntimeDirectoryPrefix) {
		if !own {
			return fmt.Errorf("%s is not a directory of this user", parent)
		}
		return nil
	}
	if !own && info.Mode()&os.ModeSticky == 0 {
		return fmt.Errorf("%s is a directory that others may rename entries in", parent)
	}
	return nil
}
