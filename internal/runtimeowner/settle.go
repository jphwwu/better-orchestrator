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
	groupGone    func(group int) bool
	liveMember   func(group int) (bool, error)
	kill         func(group int) error
	finder       func(marker Marker) (Finder, error)
}{
	boot:         bootStamp,
	processStart: processgroup.LeaderStart,
	groupGone:    processgroup.Gone,
	liveMember:   processgroup.HasLiveMember,
	kill:         processgroup.Kill,
	finder: func(marker Marker) (Finder, error) {
		found, err := sandbox.NewProcessMarker(marker.Writable, marker.Protected)
		return found, err
	},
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

func settle(ctx context.Context, dir, id string) error {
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
	if err := settleRecord(ctx, record); err != nil {
		return fmt.Errorf("the %s runtime attempt %s: %w", record.Runtime, record.Attempt, err)
	}
	if err := os.Remove(recordPath(dir, id)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove the record of the %s runtime attempt %s: %w", record.Runtime, record.Attempt, err)
	}
	return syncDirectory(dir)
}

func settleRecord(ctx context.Context, record Record) error {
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
	if record.Group != 0 {
		if err := endGroup(ctx, record); err != nil {
			return err
		}
	}
	if record.Marker != nil {
		if err := endSandbox(*record.Marker); err != nil {
			return err
		}
	}
	if record.Outside {
		return errors.New("a command may have run outside the sandbox, and nothing finds it once the runtime ended: " +
			"check the processes that use the worker's worktree, then remove the record")
	}
	return nil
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
// identity is looked at again immediately before the signal. The kernel gives
// no new process the number of a group that still has a member, so a group with
// members and without its leader can only be the recorded one.
func endGroup(ctx context.Context, record Record) error {
	if probes.groupGone(record.Group) {
		return nil
	}
	started, err := probes.processStart(record.Group)
	if err != nil {
		return fmt.Errorf("could not read when the leader of process group %d started: %w", record.Group, err)
	}
	if started != 0 && started != record.Started {
		// Another program has the number now, so the group it led had no
		// member left: the kernel does not reuse a group's number while it has
		// one. The program is no business of ours.
		return nil
	}
	if started == 0 {
		live, err := probes.liveMember(record.Group)
		if err != nil {
			return fmt.Errorf("could not look for members of process group %d: %w", record.Group, err)
		}
		if !live {
			return nil
		}
	}
	// Again, as late as possible before the signal.
	if again, err := probes.processStart(record.Group); err != nil || again != started {
		return fmt.Errorf("process group %d changed while it was checked: %v", record.Group, err)
	}
	if err := probes.kill(record.Group); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("could not end process group %d: %w", record.Group, err)
	}
	deadline := time.NewTimer(endGroupLimit)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for !probes.groupGone(record.Group) {
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for process group %d to end was stopped: %w", record.Group, ctx.Err())
		case <-deadline.C:
			return fmt.Errorf("process group %d still runs", record.Group)
		case <-tick.C:
		}
	}
	return nil
}

// endSandbox ends the processes of the sandbox that the marker directories name
// and confirms that none is left. After a restart of the machine or a runtime's
// cleanup the directories may be missing; the kernel judges a path by its name
// alone, so empty directories in their place do.
func endSandbox(marker Marker) error {
	if err := ownMarkerDirectories(marker); err != nil {
		return fmt.Errorf("look for the processes of the sandbox: %w", err)
	}
	found, err := probes.finder(marker)
	if err != nil {
		return fmt.Errorf("look for the processes of the sandbox: %w", err)
	}
	if _, err := found.EndProcesses(nil); err != nil {
		return fmt.Errorf("could not confirm that the sandbox has no process: %w", err)
	}
	return nil
}

// ownMarkerDirectories makes the missing marker directories and refuses
// anything that is not a directory of this user. Only a directory whose name
// begins with sandbox.RuntimeDirectoryPrefix, or one directly below such a
// directory, is made.
func ownMarkerDirectories(marker Marker) error {
	for _, dir := range []string{marker.Writable, marker.Protected} {
		if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
			return fmt.Errorf("%q is no clean absolute path", dir)
		}
		info, err := os.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			if !withinRuntimeDirectory(dir) {
				return fmt.Errorf("%s is missing and is no directory of the runtimes", dir)
			}
			if err := makeMissing(dir); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if owner, ok := info.Sys().(*syscall.Stat_t); !info.IsDir() || !ok || int(owner.Uid) != os.Getuid() {
			return fmt.Errorf("%s is not a directory of this user", dir)
		}
	}
	return nil
}

// withinRuntimeDirectory reports whether dir is a runtime directory or lies
// directly in one: the shapes of the markers (a directory of its own, or a
// sibling pair below a runtime directory).
func withinRuntimeDirectory(dir string) bool {
	prefix := sandbox.RuntimeDirectoryPrefix
	return strings.HasPrefix(filepath.Base(dir), prefix) || strings.HasPrefix(filepath.Base(filepath.Dir(dir)), prefix)
}

// makeMissing makes dir, and its parent first when that is a runtime
// directory that is missing too. Nothing further up is made.
func makeMissing(dir string) error {
	parent := filepath.Dir(dir)
	if _, err := os.Lstat(parent); errors.Is(err, fs.ErrNotExist) && strings.HasPrefix(filepath.Base(parent), sandbox.RuntimeDirectoryPrefix) {
		if err := os.Mkdir(parent, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}
