//go:build darwin

package sandbox

/*
#include <stdlib.h>
#include <sys/types.h>
#include <libproc.h>

int sandbox_check(pid_t pid, const char *operation, int type, ...);

static int sandboxed(pid_t pid) { return sandbox_check(pid, NULL, 0); }

// SANDBOX_FILTER_PATH | SANDBOX_CHECK_NO_REPORT
static int may_write(pid_t pid, const char *path) {
	return sandbox_check(pid, "file-write-data", 1 | 0x40000000, path);
}
*/
import "C"

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// ProcessMarker identifies every process of one worker sandbox, also one
// that left its process group and its parent (setsid and a double fork):
// the kernel answers for each process whether its sandbox lets it write the
// worker's own directory. A process qualifies when it is sandboxed, may
// write writable, and may not write protected. protected sits next to
// writable outside the worker's reach, so a sandbox that allows both (one
// granting all of the temporary directory, say) is someone else's.
//
// The worker must not be able to remove or rename writable itself; the
// worker sandboxes deny that.
type ProcessMarker struct {
	writable, protected string
}

// NewProcessMarker checks both directories.
func NewProcessMarker(writable, protected string) (ProcessMarker, error) {
	marker := ProcessMarker{writable: writable, protected: protected}
	return marker, marker.check()
}

// check makes sure both directories are real directories of the user, at
// every use: a link in their place would let the kernel answer for another
// path. A protected directory that is gone is made again: macOS removes an
// empty one from /tmp after three days, also under a worker that still runs,
// and only its path counts. A runtime directory closed around it stays closed
// (MakeDirectoryIn).
func (m ProcessMarker) check() error {
	if err := makeMissingDirectory(m.protected); err != nil {
		return err
	}
	for _, dir := range []string{m.writable, m.protected} {
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !info.IsDir() || !ok || stat.Uid != uint32(os.Getuid()) {
			return fmt.Errorf("%s is not a directory of this user", dir)
		}
	}
	return nil
}

// Processes returns the processes of the worker sandbox that run now.
func (m ProcessMarker) Processes() (map[int]bool, error) {
	return m.processes(m.matches)
}

type markerProbe func(int) (bool, error)

func (m ProcessMarker) processes(match markerProbe) (map[int]bool, error) {
	if err := m.check(); err != nil {
		return nil, err
	}
	processes, err := listProcesses()
	if err != nil {
		return nil, err
	}

	found := make(map[int]bool)
	processes.visit(true, func(pid int) bool {
		if found[pid] {
			return false
		}
		ok, probeErr := match(pid)
		if probeErr != nil {
			// A process may have exited between the two permission checks.
			// Only a confirmed exit makes an inconclusive probe harmless.
			started, _, stateErr := processState(pid)
			if stateErr != nil || started != 0 {
				err = errors.Join(err, fmt.Errorf("identify process %d: %w", pid, errors.Join(probeErr, stateErr)))
			}
			return false
		}
		if !ok {
			return false
		}
		found[pid] = true
		return true
	})
	if err != nil {
		return nil, err
	}
	return found, nil
}

// EndProcesses ends every process of the worker sandbox except those in
// keep, and returns how many it ended.
func (m ProcessMarker) EndProcesses(keep map[int]bool) (int, error) {
	return m.endProcesses(keep, m.matches)
}

func (m ProcessMarker) endProcesses(keep map[int]bool, match markerProbe) (int, error) {
	if err := m.check(); err != nil {
		return 0, err
	}
	ended, err := endProcesses(func(pid int, _ map[int]int) bool {
		if keep[pid] {
			return false
		}
		// Only signal a confirmed match. The final look below must also
		// account for any process that remains unidentifiable.
		ok, err := match(pid)
		return ok && err == nil
	}, true)

	// Polling cannot guarantee to catch processes that keep changing their
	// PID, so look once more and report any that still run. Without that look
	// nothing is confirmed.
	time.Sleep(50 * time.Millisecond)
	left, listErr := m.processes(match)
	if listErr != nil {
		return ended, errors.Join(err, fmt.Errorf("could not look for processes that still run: %w", listErr))
	}
	for pid := range keep {
		delete(left, pid)
	}
	if len(left) != 0 {
		err = errors.Join(err, fmt.Errorf("%d processes of the worker's sandbox still run", len(left)))
	}
	return ended, err
}

func (m ProcessMarker) matches(pid int) (bool, error) {
	id := C.pid_t(pid)
	if C.sandboxed(id) != 1 {
		return false, nil
	}
	return m.matchesWriteAccess(func(path string) int {
		name := C.CString(path)
		defer C.free(unsafe.Pointer(name))
		return int(C.may_write(id, name))
	})
}

func (m ProcessMarker) matchesWriteAccess(check func(string) int) (bool, error) {
	// sandbox_check returns 0 for permission and 1 for denial.
	switch check(m.writable) {
	case 1:
		return false, nil
	case 0:
		switch check(m.protected) {
		case 0:
			return false, nil
		case 1:
			return true, nil
		}
	}
	return false, errors.New("could not verify sandbox marker permissions")
}

// Descendants returns the processes below root in the process tree.
func Descendants(root int) (map[int]bool, error) {
	processes, err := userProcesses()
	if err != nil {
		return nil, err
	}
	found := make(map[int]bool)
	for _, pid := range processes.newestFirst {
		if below(pid, root, processes.parents) {
			found[pid] = true
		}
	}
	return found, nil
}

// ProcessExecutable returns the executable path reported by the kernel, or
// the empty string if it cannot be identified. Process arguments do not count.
func ProcessExecutable(pid int) string {
	var path [C.PROC_PIDPATHINFO_MAXSIZE]C.char
	if C.proc_pidpath(C.int(pid), unsafe.Pointer(&path[0]), C.uint32_t(len(path))) <= 0 {
		return ""
	}
	return C.GoString(&path[0])
}

// EndDescendants ends every process below root in the process tree except
// those kept by the predicate, and returns how many it ended. A
// process that detached from the tree (its parent exited, so launchd
// adopted it) is not found.
func EndDescendants(root int, keep func(pid, parent int) bool) (int, error) {
	// A PID outside the list has no known parent, so there is nothing to
	// follow.
	return endProcesses(func(pid int, parents map[int]int) bool {
		return below(pid, root, parents) && (keep == nil || !keep(pid, parents[pid]))
	}, false)
}

func below(pid, root int, parents map[int]int) bool {
	for parent, steps := parents[pid], 0; parent > 1 && steps < 1000; parent, steps = parents[parent], steps+1 {
		if parent == root {
			return true
		}
	}
	return false
}

// changeTime returns a file's status change time.
func changeTime(info os.FileInfo) time.Time {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return time.Unix(stat.Ctimespec.Unix())
	}
	return info.ModTime()
}

// processList is the processes of the user at one moment.
type processList struct {
	// newestFirst holds the PIDs, the most recently started process
	// first.
	newestFirst []int
	// parents maps each PID to its parent's PID, and started to the time it
	// started, as processState gives it.
	parents map[int]int
	started map[int]int64
}

// macOS hands out PIDs in ascending order and starts again at firstPID after
// lastPID. followSpan is how many PIDs a look follows from the newest listed
// process, and again from each hit; asking for one takes about a microsecond.
const (
	firstPID   = 100
	lastPID    = 99998
	followSpan = 256
)

// visit offers try every listed process, newest first. With follow it first
// walks the PIDs from the newest one upwards, whether listed or not: listing
// takes longer than one generation of a process that keeps forking lives, so
// the live generation is often one the list does not have yet. try reports a
// hit, which extends the walk. The walk is no guarantee: a process more than
// followSpan past the newest listed one and the last hit is not reached.
func (l processList) visit(follow bool, try func(pid int) bool) {
	if follow && len(l.newestFirst) > 0 {
		pid := l.newestFirst[0]
		for left := followSpan; left > 0 && pid <= lastPID; left-- {
			if try(pid) {
				left = followSpan
			}
			if pid++; pid > lastPID {
				pid = firstPID
			}
		}
	}
	for _, pid := range l.newestFirst {
		try(pid)
	}
}

// userProcesses lists every process of the user.
func userProcesses() (processList, error) {
	list, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return processList{}, fmt.Errorf("list processes: %w", err)
	}

	// The real user ID: a setuid program the worker starts keeps it.
	uid := uint32(os.Getuid())
	processes := processList{newestFirst: make([]int, 0, len(list)), parents: make(map[int]int, len(list)), started: make(map[int]int64, len(list))}
	for _, process := range list {
		if process.Eproc.Pcred.P_ruid == uid {
			pid := int(process.Proc.P_pid)
			processes.newestFirst = append(processes.newestFirst, pid)
			processes.parents[pid] = int(process.Eproc.Ppid)
			processes.started[pid] = startTime(process.Proc.P_starttime)
		}
	}
	// The kernel lists the newest process first today, but does not promise
	// it; sort by start time and keep its order where the times are equal.
	sort.SliceStable(processes.newestFirst, func(i, j int) bool {
		return processes.started[processes.newestFirst[i]] > processes.started[processes.newestFirst[j]]
	})
	return processes, nil
}

// quietRounds is how many looks in a row must find no new matching process
// before endProcesses kills what it stopped. A process that forks and lets
// its parent exit changes its PID between one look and the next; it is
// stopped in one of the looks, and a stopped process cannot fork again.
const quietRounds = 25

// endTimeout bounds how long endProcesses keeps finding new processes.
// Looks that find nothing new may go on past it, so that a slow process
// list on a loaded machine still completes its quietRounds instead of being
// reported as churn; quietTimeout bounds those.
const (
	endTimeout   = 5 * time.Second
	quietTimeout = 30 * time.Second
)

// listProcesses, processState and signalProcess are seams for tests.
var (
	listProcesses = userProcesses
	processState  = kernelProcessState
	signalProcess = syscall.Kill
)

// kernelProcessState reads when a process started, 0 for one that is gone, and
// whether it is suspended.
func kernelProcessState(pid int) (started int64, suspended bool, err error) {
	found, err := unix.SysctlKinfoProcSlice("kern.proc.pid", pid)
	if err != nil || len(found) == 0 {
		return 0, false, err
	}
	// SSTOP of <sys/proc.h>.
	const stoppedState = 4
	process := found[0].Proc
	return startTime(process.P_starttime), process.P_stat == stoppedState, nil
}

func startTime(started unix.Timeval) int64 { return started.Sec*1_000_000 + int64(started.Usec) }

// stopMatching stops the process a look found and returns when it started. A
// PID can pass to another program at any moment, so the process is known by its
// start time too: the one listed, or for a PID the list lacks one that is read
// before the process is matched again. It is read right before the signal and
// right after it. Between a look and its signal a tiny gap remains, which the
// system gives no means to close; what got the PID in it goes on again. gone
// says that the process ended first, and err that nobody knows what it does.
func stopMatching(pid int, processes processList, match func(pid int, parents map[int]int) bool) (started int64, gone bool, err error) {
	started, listed := processes.started[pid]
	if !listed {
		if started, _, err = processState(pid); err != nil {
			return 0, false, fmt.Errorf("identify process %d: %w", pid, err)
		}
		if started == 0 || !match(pid, processes.parents) {
			return 0, true, nil
		}
	}
	now, suspended, err := processState(pid)
	if err != nil {
		return 0, false, fmt.Errorf("identify process %d: %w", pid, err)
	}
	if now != started {
		return 0, true, nil
	}
	if err := signalProcess(pid, syscall.SIGSTOP); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return 0, true, nil
		}
		return 0, false, fmt.Errorf("stop process %d: %w", pid, err)
	}
	now, _, err = processState(pid)
	if err == nil && now == started {
		return started, false, nil
	}
	if !suspended {
		_ = signalProcess(pid, syscall.SIGCONT)
	}
	if err != nil {
		return 0, false, fmt.Errorf("identify process %d: %w", pid, err)
	}
	return 0, true, nil
}

// endProcesses stops every matching process of the user until quietRounds
// looks in a row find no new one, and then kills them all. follow is passed to
// processList.visit; only a match that needs no listed parent can use it.
func endProcesses(match func(pid int, parents map[int]int) bool, follow bool) (int, error) {
	self := os.Getpid()
	stopped := make(map[int]int64)
	// unresolved are the processes the last look matched and could not stop.
	var unresolved error
	start := time.Now()
	quiet := 0
	for quiet < quietRounds {
		elapsed := time.Since(start)
		// Past endTimeout only a quiet search goes on: the last look found
		// nothing new.
		if elapsed >= quietTimeout || (elapsed >= endTimeout && quiet == 0) {
			break
		}

		processes, err := listProcesses()
		if err != nil {
			return 0, err
		}

		// Newest first: a process that forks and lets its parent exit lives
		// for well under a millisecond, while matching every process of the
		// user takes several. In any other order the generation that is
		// still alive is gone before its turn in nearly every look, and 25
		// quiet looks prove nothing (ticket 16 of the hardening run).
		found := false
		unresolved = nil
		processes.visit(follow, func(pid int) bool {
			if pid <= 1 || pid == self || stopped[pid] != 0 || !match(pid, processes.parents) {
				return false
			}
			started, gone, err := stopMatching(pid, processes, match)
			switch {
			case err != nil:
				unresolved = errors.Join(unresolved, err)
			case !gone:
				stopped[pid] = started
			}
			// Also one that ended by itself: it can have left a child.
			found = true
			return true
		})
		if found {
			quiet = 0
		} else {
			quiet++
		}
	}

	errs := unresolved
	for pid, started := range stopped {
		now, _, err := processState(pid)
		if err == nil && now != started {
			// It ended, and the PID may be another program's.
			continue
		}
		if err == nil {
			err = signalProcess(pid, syscall.SIGKILL)
		}
		if err != nil && !errors.Is(err, syscall.ESRCH) {
			errs = errors.Join(errs, fmt.Errorf("end process %d: %w", pid, err))
		}
	}
	switch {
	case quiet >= quietRounds || unresolved != nil:
	case quiet == 0:
		errs = errors.Join(errs, errors.New("processes kept appearing while ending them"))
	default:
		errs = errors.Join(errs, fmt.Errorf("the process list was too slow for %d quiet looks in %v", quietRounds, quietTimeout))
	}
	return len(stopped), errs
}
