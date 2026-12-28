//go:build darwin

package sandbox

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func alive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

// readPID waits for a process to write its PID into path.
func readPID(t *testing.T, path string) int {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		data, err := os.ReadFile(path)
		if pid, convErr := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && convErr == nil && pid > 0 {
			return pid
		}
	}
	t.Fatalf("no PID in %s", path)
	return 0
}

// A worker's process can leave its process group and its parent (setsid and
// a double fork) and keep running after the request. EndProcesses finds it
// by its sandbox and ends it; processes in other sandboxes and outside any
// sandbox keep running.
func TestEndProcessesEndsEveryProcessOfTheWorkersSandbox(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writable, protected, pids := filepath.Join(root, "writable"), filepath.Join(root, "protected"), filepath.Join(root, "pids")
	for _, dir := range []string{writable, protected, pids} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	marker, err := NewProcessMarker(writable, protected)
	if err != nil {
		t.Fatal(err)
	}

	start := func(profile, name string) {
		t.Helper()
		// The inner shell detaches twice and records its PID.
		script := `( sh -c 'echo $$ > ` + filepath.Join(pids, name) + `; exec sleep 60' & ) ; exit 0`
		args := []string{"/bin/sh", "-c", script}
		if profile != "" {
			args = append([]string{"/usr/bin/sandbox-exec", "-p", profile}, args...)
		}
		command := exec.Command(args[0], args[1:]...)
		command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := command.Run(); err != nil {
			t.Fatal(err)
		}
	}
	workerProfile := `(version 1)(allow default)(deny file-write*)(allow file-write* (subpath "` + writable + `") (subpath "` + pids + `"))`
	broadProfile := `(version 1)(allow default)(deny file-write*)(allow file-write* (subpath "` + root + `"))`
	start(workerProfile, "worker")
	start(broadProfile, "broad")
	start("", "outside")

	worker, broad, outside := readPID(t, filepath.Join(pids, "worker")), readPID(t, filepath.Join(pids, "broad")), readPID(t, filepath.Join(pids, "outside"))
	t.Cleanup(func() {
		for _, pid := range []int{worker, broad, outside} {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})

	ended, err := marker.EndProcesses(nil)
	if err != nil {
		t.Fatal(err)
	}
	if ended < 1 {
		t.Errorf("ended %d processes", ended)
	}
	time.Sleep(200 * time.Millisecond)
	if alive(worker) {
		t.Error("the worker's detached process still runs")
	}
	if !alive(broad) || !alive(outside) {
		t.Errorf("a process of another sandbox or outside any sandbox was ended: broad %v, outside %v", alive(broad), alive(outside))
	}
}

// A process that forks and lets its parent exit, again and again, changes
// its PID faster than one look at the process list. It must still end.
func TestProcessMarkerMakesAMissingProtectedDirectoryAgain(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writable, protected := filepath.Join(root, "writable"), filepath.Join(root, "protected")
	for _, dir := range []string{writable, protected} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	marker, err := NewProcessMarker(writable, protected)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(protected); err != nil {
		t.Fatal(err)
	}
	if ended, err := marker.EndProcesses(nil); err != nil || ended != 0 {
		t.Fatalf("EndProcesses = %d, %v; want an answer after the cleaning of /tmp", ended, err)
	}
	if err := os.Remove(protected); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(writable, protected); err != nil {
		t.Fatal(err)
	}
	if _, err := marker.EndProcesses(nil); err == nil {
		t.Error("a link in the place of the protected directory was taken")
	}
}

// A runtime closes the directory around both markers (mode 0500) while it
// runs. macOS removes an empty protected directory from /tmp after three days
// also there, and the marker must make it again without leaving the
// directory open.
func TestProcessMarkerMakesAMissingProtectedDirectoryAgainInAClosedDirectory(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writable, protected := filepath.Join(root, "writable"), filepath.Join(root, "protected")
	for _, dir := range []string{writable, protected} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	marker, err := NewProcessMarker(writable, protected)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(protected); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })

	if ended, err := marker.EndProcesses(nil); err != nil || ended != 0 {
		t.Fatalf("EndProcesses = %d, %v; want an answer after the cleaning of /tmp", ended, err)
	}
	if info, err := os.Lstat(protected); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Errorf("protected = %v, %v; want a private directory", info, err)
	}
	if info, err := os.Lstat(root); err != nil || info.Mode().Perm() != 0o500 {
		t.Errorf("the closed directory = %v, %v; want mode 0500 again", info, err)
	}
}

// While the closed directory is open for the making, a command of the worker
// could rename the writable directory and put another real directory in its
// place, and make the protected one first too. The marker refuses once it
// notices, and the directory stays closed.
func TestProcessMarkerRefusesADirectorySwappedWhileTheClosedDirectoryWasOpen(t *testing.T) {
	for _, makesProtected := range []bool{false, true} {
		t.Run(fmt.Sprintf("protected made by the command: %v", makesProtected), func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			writable, protected := filepath.Join(root, "writable"), filepath.Join(root, "protected")
			for _, dir := range []string{writable, protected} {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			marker, err := NewProcessMarker(writable, protected)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(protected); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(root, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(root, 0o700) })

			whileOpen = func() {
				if err := os.Rename(writable, filepath.Join(root, "moved")); err != nil {
					t.Error(err)
				}
				if err := os.Mkdir(writable, 0o700); err != nil {
					t.Error(err)
				}
				if makesProtected {
					if err := os.Mkdir(protected, 0o700); err != nil {
						t.Error(err)
					}
				}
			}
			t.Cleanup(func() { whileOpen = func() {} })

			if _, err := marker.Processes(); err == nil {
				t.Error("a directory put in the place of the writable one while the closed directory was open was taken")
			}
			if info, err := os.Lstat(root); err != nil || info.Mode().Perm() != 0o500 {
				t.Errorf("the closed directory = %v, %v; want mode 0500 again", info, err)
			}
		})
	}
}

func TestEndProcessesEndsAProcessThatKeepsChangingItsPID(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writable, protected := filepath.Join(root, "writable"), filepath.Join(root, "protected")
	for _, dir := range []string{writable, protected} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	marker, err := NewProcessMarker(writable, protected)
	if err != nil {
		t.Fatal(err)
	}

	// A compiled hopper is far faster than a script; it gives up after 20 s
	// so a failing test cannot leave it running. Every 16th generation it
	// appends a byte to the ticks file: that file only grows while some
	// generation of the hopper is alive, which Processes() cannot show
	// reliably (each generation lives for well under a millisecond).
	ticks := filepath.Join(writable, "ticks")
	source, binary := filepath.Join(root, "hopper.c"), filepath.Join(root, "hopper")
	program := `#include <fcntl.h>
#include <stdlib.h>
#include <time.h>
#include <unistd.h>
int main(void) {
	time_t start = time(NULL);
	unsigned long generation = 0;
	if (fork()) return 0;
	setsid();
	for (;;) {
		if (time(NULL) > start + 20) _exit(0);
		if (++generation % 16 == 0) {
			int fd = open("` + ticks + `", O_WRONLY | O_APPEND | O_CREAT, 0600);
			if (fd >= 0) { write(fd, "x", 1); close(fd); }
		}
		pid_t child = fork();
		if (child > 0) _exit(0);
	}
}
`
	if err := os.WriteFile(source, []byte(program), 0600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("/usr/bin/cc", "-o", binary, source).CombinedOutput(); err != nil {
		t.Skipf("no C compiler: %v %s", err, output)
	}
	tickCount := func() int64 {
		info, err := os.Stat(ticks)
		if err != nil {
			return 0
		}
		return info.Size()
	}

	profile := `(version 1)(allow default)(deny file-write*)(allow file-write* (literal "/dev/null") (subpath "` + writable + `"))`
	hopper := exec.Command("/usr/bin/sandbox-exec", "-p", profile, binary)
	if err := hopper.Run(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = marker.EndProcesses(nil) })
	for deadline := time.Now().Add(5 * time.Second); tickCount() == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the hopper does not run, the test proves nothing")
		}
	}

	if _, err := marker.EndProcesses(nil); err != nil {
		t.Fatal(err)
	}
	atEnd := tickCount()
	time.Sleep(300 * time.Millisecond)
	if left, err := marker.Processes(); err != nil || len(left) != 0 {
		t.Fatalf("processes of the sandbox still run: %v, %v", left, err)
	}
	if later := tickCount(); later != atEnd {
		t.Fatalf("a generation of the hopper still runs: %d ticks when the cleanup ended, %d 300 ms later", atEnd, later)
	}
}

// Listing takes longer than one generation of a process that keeps forking
// lives, so a list often lacks the live one. The cleanup follows the PIDs
// past the newest process it has listed and ends it, as long as it is within
// followSpan of that process or of the last hit.
func TestCleanupReachesAProcessTheListDoesNotHaveYet(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writable, protected := filepath.Join(root, "writable"), filepath.Join(root, "protected")
	for _, dir := range []string{writable, protected} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	marker, err := NewProcessMarker(writable, protected)
	if err != nil {
		t.Fatal(err)
	}

	start := func(args ...string) *exec.Cmd {
		t.Helper()
		command := exec.Command(args[0], args[1:]...)
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = command.Process.Kill(); _ = command.Wait() })
		return command
	}
	older := start("/bin/sleep", "30")
	profile := `(version 1)(allow default)(deny file-write*)(allow file-write* (subpath "` + writable + `"))`
	unlisted := start("/usr/bin/sandbox-exec", "-p", profile, "/bin/sleep", "30").Process.Pid

	// The list ends just before the unlisted process, so the test does not
	// depend on how many other processes start meanwhile.
	original := listProcesses
	listProcesses = func() (processList, error) {
		return processList{newestFirst: []int{unlisted - 1, older.Process.Pid}}, nil
	}
	t.Cleanup(func() { listProcesses = original })

	// sandbox-exec applies the profile a moment after it started.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		found, err := marker.Processes()
		if err != nil {
			t.Fatal(err)
		}
		if found[unlisted] {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the unlisted process %d was not found: %v", unlisted, found)
		}
	}

	// The killed process stays a zombie until the cleanup of this test waits
	// for it, and the sandbox no longer answers for a zombie.
	ended, err := marker.EndProcesses(nil)
	if err != nil {
		t.Fatal(err)
	}
	if ended != 1 {
		t.Errorf("ended %d processes, want the unlisted one", ended)
	}
	// A killed child stays a zombie, which alive would still report.
	var status syscall.WaitStatus
	if reaped, err := syscall.Wait4(older.Process.Pid, &status, syscall.WNOHANG, nil); err != nil || reaped != 0 {
		t.Errorf("the listed process outside the sandbox was ended: reaped %d, %v", reaped, err)
	}
}

// A hit moves the end of the walk, so a chain of new processes is followed
// further than followSpan.
func TestAHitExtendsTheWalkOverNewPIDs(t *testing.T) {
	const newest = 1000
	hit, beyond := newest+followSpan-1, newest+2*followSpan-2
	visited := make(map[int]bool)
	list := processList{newestFirst: []int{newest}}
	list.visit(true, func(pid int) bool {
		visited[pid] = true
		return pid == hit
	})

	if !visited[beyond] || visited[beyond+1] {
		t.Errorf("visited the end of the walk %v, one past it %v", visited[beyond], visited[beyond+1])
	}
}

// macOS starts again at low PIDs after the highest one.
func TestFollowingNewPIDsContinuesPastTheHighestPID(t *testing.T) {
	visited := make(map[int]bool)
	list := processList{newestFirst: []int{lastPID - 1}}
	list.visit(true, func(pid int) bool {
		visited[pid] = true
		return false
	})

	if !visited[lastPID] || !visited[firstPID] || visited[lastPID+1] {
		t.Errorf("visited the highest PID %v, the first one %v, one past the highest %v", visited[lastPID], visited[firstPID], visited[lastPID+1])
	}
}

// The cleanup reaches a process that keeps forking only if it looks at the
// newest processes first.
func TestUserProcessesListsTheNewestProcessFirst(t *testing.T) {
	older := exec.Command("/bin/sleep", "30")
	if err := older.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = older.Process.Kill(); _ = older.Wait() })
	time.Sleep(20 * time.Millisecond)
	newer := exec.Command("/bin/sleep", "30")
	if err := newer.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = newer.Process.Kill(); _ = newer.Wait() })

	processes, err := userProcesses()
	if err != nil {
		t.Fatal(err)
	}
	position := make(map[int]int, len(processes.newestFirst))
	for i, pid := range processes.newestFirst {
		position[pid] = i
	}
	olderAt, olderFound := position[older.Process.Pid]
	newerAt, newerFound := position[newer.Process.Pid]
	if !olderFound || !newerFound {
		t.Fatalf("the started processes are missing from the list: older %v, newer %v", olderFound, newerFound)
	}
	if newerAt > olderAt {
		t.Errorf("the newer process is at %d, after the older one at %d", newerAt, olderAt)
	}
}

// A command the user allowed outside the Codex sandbox has no sandbox to
// find it by; its children are found below the runtime in the process tree.
func TestEndDescendantsEndsChildrenButNotTheRoot(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parent := exec.Command("/bin/sh", "-c", "sleep 60 & echo $! > "+filepath.Join(root, "pid")+"; wait")
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = parent.Process.Kill(); _ = parent.Wait() })
	child := readPID(t, filepath.Join(root, "pid"))
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })

	if _, err := EndDescendants(parent.Process.Pid, nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if alive(child) {
		t.Error("the child still runs")
	}
	if !alive(parent.Process.Pid) {
		t.Error("the root was ended")
	}
}

// On a loaded machine one look at the process list can take long enough
// that 25 quiet looks pass the time limit. Looks that find nothing new are
// not churn: the cleanup finishes its quiet looks and reports no error.
func TestSlowQuietScanIsNotReportedAsProcessChurn(t *testing.T) {
	looks := 0
	original := listProcesses
	listProcesses = func() (processList, error) {
		looks++
		time.Sleep(endTimeout/quietRounds + 20*time.Millisecond)
		return original()
	}
	t.Cleanup(func() { listProcesses = original })

	ended, err := endProcesses(func(int, map[int]int) bool { return false }, false)
	if err != nil {
		t.Fatalf("a quiet scan was reported: %v", err)
	}
	if ended != 0 {
		t.Errorf("ended %d processes", ended)
	}
	if looks < quietRounds {
		t.Errorf("declared the processes ended after %d looks, want at least %d", looks, quietRounds)
	}
}

// Processes that keep appearing until the time limit are still reported,
// and the time limit still ends the search.
func TestProcessChurnUntilTheTimeLimitIsReported(t *testing.T) {
	// PIDs above the system's limit: no real process is touched.
	next := 1 << 30
	originalList, originalState, originalSignal := listProcesses, processState, signalProcess
	listProcesses = func() (processList, error) {
		time.Sleep(time.Millisecond)
		next++
		return processList{newestFirst: []int{next}, parents: map[int]int{next: 1}}, nil
	}
	processState = func(int) (int64, bool, error) { return 1, false, nil }
	signalProcess = func(int, syscall.Signal) error { return nil }
	t.Cleanup(func() { listProcesses, processState, signalProcess = originalList, originalState, originalSignal })

	start := time.Now()
	_, err := endProcesses(func(int, map[int]int) bool { return true }, false)
	if err == nil || !strings.Contains(err.Error(), "kept appearing") {
		t.Fatalf("churn was not reported: %v", err)
	}
	if elapsed := time.Since(start); elapsed > endTimeout+time.Second {
		t.Errorf("the search ran %v, longer than its limit %v", elapsed, endTimeout)
	}
}

// Without the last look nothing is known to have ended.
func TestEndProcessesReportsALastLookThatFailed(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writable, protected := filepath.Join(root, "writable"), filepath.Join(root, "protected")
	for _, dir := range []string{writable, protected} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	marker, err := NewProcessMarker(writable, protected)
	if err != nil {
		t.Fatal(err)
	}
	looks, failure := 0, errors.New("the kernel gave no list")
	original := listProcesses
	t.Cleanup(func() { listProcesses = original })
	listProcesses = func() (processList, error) {
		if looks++; looks > quietRounds {
			return processList{}, failure
		}
		return processList{}, nil
	}
	if _, err := marker.EndProcesses(nil); !errors.Is(err, failure) {
		t.Errorf("end = %v, want the failure of the last look", err)
	}
}

// fakeProcess lets one look find a process that started at 5, with an
// impossible PID, and answers for it. It returns the signals sent to it.
func fakeProcess(t *testing.T, always bool, state func(read int) (int64, bool, error), signal func(syscall.Signal) error) *[]syscall.Signal {
	t.Helper()
	const pid = 1 << 30
	originalList, originalState, originalSignal := listProcesses, processState, signalProcess
	t.Cleanup(func() { listProcesses, processState, signalProcess = originalList, originalState, originalSignal })
	looks, reads := 0, 0
	listProcesses = func() (processList, error) {
		time.Sleep(time.Millisecond)
		if looks++; looks > 1 && !always {
			return processList{}, nil
		}
		return processList{newestFirst: []int{pid}, parents: map[int]int{pid: 7}, started: map[int]int64{pid: 5}}, nil
	}
	processState = func(int) (int64, bool, error) { reads++; return state(reads) }
	var signals []syscall.Signal
	signalProcess = func(_ int, sent syscall.Signal) error {
		signals = append(signals, sent)
		if signal == nil {
			return nil
		}
		return signal(sent)
	}
	return &signals
}

// The PID of a process can pass to another program at any moment. That program
// goes on, and one that was suspended stays so.
func TestEndProcessesSparesAProgramThatGotThePID(t *testing.T) {
	for name, test := range map[string]struct {
		// starts are the start times read for the PID, the last one for good.
		starts    []int64
		suspended bool
		signals   []syscall.Signal
	}{
		"nobody got it":                    {[]int64{5}, false, []syscall.Signal{syscall.SIGSTOP, syscall.SIGKILL}},
		"before the stop":                  {[]int64{6}, false, nil},
		"before the stop, suspended":       {[]int64{6}, true, nil},
		"gone before the stop":             {[]int64{0}, false, nil},
		"right before the stop":            {[]int64{5, 6}, false, []syscall.Signal{syscall.SIGSTOP, syscall.SIGCONT}},
		"right before the stop, suspended": {[]int64{5, 6}, true, []syscall.Signal{syscall.SIGSTOP}},
		"before the kill":                  {[]int64{5, 5, 6}, false, []syscall.Signal{syscall.SIGSTOP}},
		"gone before the kill":             {[]int64{5, 5, 0}, false, []syscall.Signal{syscall.SIGSTOP}},
	} {
		t.Run(name, func(t *testing.T) {
			signals := fakeProcess(t, false, func(read int) (int64, bool, error) {
				return test.starts[min(read, len(test.starts))-1], test.suspended, nil
			}, nil)
			if _, err := endProcesses(func(int, map[int]int) bool { return true }, false); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(*signals, test.signals) {
				t.Errorf("signals = %v, want %v", *signals, test.signals)
			}
		})
	}
}

// A process that matches and cannot be stopped is no quiet look, also for a
// search without a last one. One that merely ended is no failure.
func TestProcessThatCannotBeStoppedIsReported(t *testing.T) {
	broken := errors.New("no answer from the kernel")
	here := func(int) (int64, bool, error) { return 5, false, nil }
	for name, test := range map[string]struct {
		state  func(read int) (int64, bool, error)
		signal func(syscall.Signal) error
		always bool
		want   error
	}{
		"no identity before the stop": {func(int) (int64, bool, error) { return 0, false, broken }, nil, true, broken},
		"no identity after the stop": {func(read int) (int64, bool, error) {
			if read%2 == 0 {
				return 0, false, broken
			}
			return 5, false, nil
		}, nil, true, broken},
		"no right to stop it": {here, func(syscall.Signal) error { return syscall.EPERM }, true, syscall.EPERM},
		"ended meanwhile":     {here, func(syscall.Signal) error { return syscall.ESRCH }, false, nil},
		"no answer once": {func(read int) (int64, bool, error) {
			if read == 1 {
				return 0, false, broken
			}
			return 5, false, nil
		}, nil, false, nil},
	} {
		t.Run(name, func(t *testing.T) {
			fakeProcess(t, test.always, test.state, test.signal)
			_, err := EndDescendants(7, nil)
			if !errors.Is(err, test.want) || test.want == nil && err != nil {
				t.Errorf("end = %v, want %v", err, test.want)
			}
		})
	}
}

func TestProcessMarkerRequiresExplicitDenial(t *testing.T) {
	marker, err := NewProcessMarker(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		writable  int
		protected int
		want      []syscall.Signal
	}{
		{"worker only", 0, 1, []syscall.Signal{syscall.SIGSTOP, syscall.SIGKILL}},
		{"both writable", 0, 0, nil},
		{"both denied", 1, 1, nil},
		{"worker query failed", -1, 1, nil},
		{"control query failed", 0, -1, nil},
		{"unknown control result", 0, 2, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			signals := fakeProcess(t, false, func(int) (int64, bool, error) { return 5, false, nil }, nil)
			access := map[string]int{marker.writable: tc.writable, marker.protected: tc.protected}
			_, err := marker.endProcesses(nil, func(int) (bool, error) {
				return marker.matchesWriteAccess(func(path string) int { return access[path] })
			})
			if err != nil || !slices.Equal(*signals, tc.want) {
				t.Fatalf("signals = %v, error = %v, want %v", *signals, err, tc.want)
			}
		})
	}
}

func TestProcessMarkerDoesNotConfirmAnUnresolvedLiveProcess(t *testing.T) {
	marker, err := NewProcessMarker(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		started int64
		err     error
		wantErr bool
	}{
		{"still running", 5, nil, true},
		{"state unavailable", 0, errors.New("process state unavailable"), true},
		{"already gone", 0, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			signals := fakeProcess(t, true, func(int) (int64, bool, error) { return tc.started, false, tc.err }, nil)
			ended, err := marker.endProcesses(nil, func(int) (bool, error) {
				return marker.matchesWriteAccess(func(path string) int {
					if path == marker.writable {
						return 0
					}
					return -1
				})
			})
			if (err != nil) != tc.wantErr || ended != 0 || len(*signals) != 0 {
				t.Fatalf("unresolved process: ended %d, signals %v, error %v", ended, *signals, err)
			}
		})
	}
}
