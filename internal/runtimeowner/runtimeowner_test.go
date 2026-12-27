package runtimeowner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// child is a real process that leads a group of its own, the way the runtimes
// start theirs. A goroutine reaps it, so that its exit shows at once.
type child struct {
	cmd    *exec.Cmd
	exited chan struct{}
}

func startChild(t *testing.T, script string) *child {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	c := &child{cmd: cmd, exited: make(chan struct{})}
	go func() { _ = cmd.Wait(); close(c.exited) }()
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); <-c.exited })
	return c
}

func (c *child) pid() int { return c.cmd.Process.Pid }

func (c *child) running() bool {
	select {
	case <-c.exited:
		return false
	default:
		return true
	}
}

func (c *child) started(t *testing.T) int64 {
	t.Helper()
	started, err := probes.processStart(c.pid())
	if err != nil || started == 0 {
		t.Fatalf("start time of %d: %d, %v", c.pid(), started, err)
	}
	return started
}

// exitedService returns the identity of a service that ended: a process that
// ran and was reaped.
func exitedService(t *testing.T) Process {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return Process{PID: cmd.ProcessState.Pid(), Started: 1}
}

func record(t *testing.T, dir string, change func(*Record)) Record {
	t.Helper()
	r := Record{Version: recordVersion, Attempt: "00000000000000aa", Runtime: "fixture", Service: exitedService(t)}
	change(&r)
	if err := writeRecord(dir, r); err != nil {
		t.Fatal(err)
	}
	return r
}

func exists(dir string, r Record) bool {
	_, err := os.Stat(recordPath(dir, r.Attempt))
	return err == nil
}

type fakeFinder struct {
	err  error
	left int
}

func (f *fakeFinder) EndProcesses(map[int]bool) (int, error) { f.left++; return 0, f.err }

func withFinder(t *testing.T, f Finder, err error) {
	t.Helper()
	previous := probes.finder
	probes.finder = func(Marker) (Finder, error) { return f, err }
	t.Cleanup(func() { probes.finder = previous })
}

// canonicalDir is a new directory whose path holds no link.
func canonicalDir(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// newMarker makes marker directories as the runtimes do, named as the record
// names them.
func newMarker(t *testing.T) *Marker {
	t.Helper()
	root := filepath.Join(canonicalDir(t), "better-orchestrator-fixture-1")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := &Marker{Writable: filepath.Join(root, "writable"), Protected: filepath.Join(root, "protected")}
	for _, dir := range []string{marker.Writable, marker.Protected} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	if marker.WritableID, err = identify(marker.Writable); err == nil {
		marker.ProtectedID, err = identify(marker.Protected)
	}
	if err != nil {
		t.Fatal(err)
	}
	return marker
}

func TestSettleEndsAGroupOnlyByItsRecordedIdentity(t *testing.T) {
	dir := t.TempDir()
	victim := startChild(t, "exec /bin/sleep 600")
	// The same number, another start time: a process that got the number later.
	r := record(t, dir, func(r *Record) { r.Group, r.Started = victim.pid(), victim.started(t)+7 })
	if err := Settle(t.Context(), dir, []string{r.Attempt}); err != nil {
		t.Fatalf("Settle = %v", err)
	}
	if !victim.running() {
		t.Fatal("Settle ended a process that only had the recorded number")
	}
	if exists(dir, r) {
		t.Fatal("the record of a group nothing of which is the recorded one stayed")
	}
}

func TestSettleEndsAnActiveGroupAndReleasesAfterItIsGone(t *testing.T) {
	dir := t.TempDir()
	runtime := startChild(t, "exec /bin/sleep 600")
	r := record(t, dir, func(r *Record) { r.Group, r.Started = runtime.pid(), runtime.started(t) })
	if err := Settle(t.Context(), dir, []string{r.Attempt}); err != nil {
		t.Fatalf("Settle = %v", err)
	}
	select {
	case <-runtime.exited:
	case <-time.After(5 * time.Second):
		t.Fatal("the recorded process still runs")
	}
	if exists(dir, r) {
		t.Fatal("the record stayed after the group ended")
	}
}

// leaderless starts a group whose leader exited and whose member runs on.
func leaderless(t *testing.T) (group int, member *os.Process) {
	t.Helper()
	ready := filepath.Join(canonicalDir(t), "ready")
	leader := startChild(t, "/bin/sleep 600 & echo $! > "+ready+"; exit 0")
	<-leader.exited
	waitForFile(t, ready)
	data, _ := os.ReadFile(ready)
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	member, err = os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = member.Kill() })
	return leader.pid(), member
}

func TestSettleNeverSignalsALeaderlessGroupByItsNumber(t *testing.T) {
	// The recorded group may be gone, its number reused by a new leader that has
	// exited since, with members that are none of the attempt's. The group has
	// members and no leader to compare either way.
	dir := t.TempDir()
	group, member := leaderless(t)
	signaled := false
	previous := probes.kill
	probes.kill = func(int, int64) error { signaled = true; return nil }
	t.Cleanup(func() { probes.kill = previous })
	r := record(t, dir, func(r *Record) { r.Group, r.Started = group, 12345 })

	err := Settle(t.Context(), dir, []string{r.Attempt})
	if err == nil || !strings.Contains(err.Error(), "no leader") {
		t.Fatalf("Settle = %v, want the refusal of a leaderless group", err)
	}
	if signaled || !exists(dir, r) || member.Signal(syscall.Signal(0)) != nil {
		t.Fatalf("signaled = %v, record kept = %v, member alive = %v", signaled, exists(dir, r), member.Signal(syscall.Signal(0)) == nil)
	}
}

// sweepingFinder ends the member the way the kernel's sandbox marker finds it.
type sweepingFinder struct{ member *os.Process }

func (f sweepingFinder) EndProcesses(map[int]bool) (int, error) {
	err := f.member.Kill()
	// The member is no child of ours; init reaps it.
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline) && f.member.Signal(syscall.Signal(0)) == nil; time.Sleep(5 * time.Millisecond) {
	}
	return 1, err
}

func TestSettleAcceptsALeaderlessGroupOnlyAfterTheSandboxEndedItsMembers(t *testing.T) {
	dir := t.TempDir()
	group, member := leaderless(t)
	signaled := false
	previous := probes.kill
	probes.kill = func(int, int64) error { signaled = true; return nil }
	t.Cleanup(func() { probes.kill = previous })
	r := record(t, dir, func(r *Record) { r.Group, r.Started, r.Marker = group, 12345, newMarker(t) })

	// A sandbox that finds nothing leaves the members: held.
	withFinder(t, &fakeFinder{}, nil)
	if err := Settle(t.Context(), dir, []string{r.Attempt}); err == nil || !exists(dir, r) {
		t.Fatalf("Settle = %v, record kept = %v: members that no evidence names were released", err, exists(dir, r))
	}
	// One that ends them proves the group is gone.
	withFinder(t, sweepingFinder{member}, nil)
	if err := Settle(t.Context(), dir, []string{r.Attempt}); err != nil || exists(dir, r) {
		t.Fatalf("Settle = %v, record kept = %v", err, exists(dir, r))
	}
	if signaled {
		t.Fatal("the group was signaled by its number")
	}
}

func TestSettleDoesNotTakeAFailedGroupProbeForAbsence(t *testing.T) {
	dir := t.TempDir()
	r := record(t, dir, func(r *Record) { r.Group, r.Started = 4242, 1 })
	previous := probes.groupAlive
	probes.groupAlive = func(int) (bool, error) { return false, syscall.EINVAL }
	t.Cleanup(func() { probes.groupAlive = previous })
	if err := Settle(t.Context(), dir, []string{r.Attempt}); err == nil || !exists(dir, r) {
		t.Fatalf("Settle = %v, record kept = %v", err, exists(dir, r))
	}
}

func TestSettleReleasesWhenTheGroupHasNoProcess(t *testing.T) {
	dir := t.TempDir()
	gone := startChild(t, "exit 0")
	<-gone.exited
	r := record(t, dir, func(r *Record) { r.Group, r.Started = gone.pid(), 99 })
	if err := Settle(t.Context(), dir, []string{r.Attempt}); err != nil || exists(dir, r) {
		t.Fatalf("Settle = %v, record kept = %v", err, exists(dir, r))
	}
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if data, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(data)) != "" {
			return
		}
	}
	t.Fatalf("%s did not appear", path)
}

func TestSettleReleasesWhatAnotherBootLeft(t *testing.T) {
	dir := t.TempDir()
	runtime := startChild(t, "exec /bin/sleep 600")
	previous := probes.boot
	probes.boot = func() string { return "boot-two" }
	t.Cleanup(func() { probes.boot = previous })
	r := record(t, dir, func(r *Record) {
		r.Boot, r.Group, r.Started = "boot-one", runtime.pid(), runtime.started(t)
		r.Marker = newMarker(t)
	})
	withFinder(t, &fakeFinder{err: errors.New("must not be asked")}, nil)
	if err := Settle(t.Context(), dir, []string{r.Attempt}); err != nil {
		t.Fatalf("Settle = %v", err)
	}
	if !runtime.running() || exists(dir, r) {
		t.Fatalf("running = %v, record kept = %v: a boot that is not the recorded one proves the end, and no process of this boot is touched", runtime.running(), exists(dir, r))
	}
}

func TestSettleKeepsWhatItCannotTell(t *testing.T) {
	liveService := startChild(t, "exec /bin/sleep 600")
	tests := []struct {
		name   string
		make   func(t *testing.T, dir string) (id string)
		finder Finder
		want   string
	}{
		{"service still runs", func(t *testing.T, dir string) string {
			return record(t, dir, func(r *Record) {
				r.Service = Process{PID: liveService.pid(), Started: liveService.started(t)}
				r.Marker = newMarker(t)
			}).Attempt
		}, &fakeFinder{}, "still runs"},
		{"identity not saved while the service runs", func(t *testing.T, dir string) string {
			return record(t, dir, func(r *Record) {
				r.Service = Process{PID: liveService.pid(), Started: liveService.started(t)}
				r.Starting = true
			}).Attempt
		}, nil, "still runs"},
		{"the sandbox cannot be searched", func(t *testing.T, dir string) string {
			return record(t, dir, func(r *Record) { r.Marker = newMarker(t) }).Attempt
		}, &fakeFinder{err: errors.New("process list refused")}, "process list refused"},
		{"command outside the sandbox", func(t *testing.T, dir string) string {
			return record(t, dir, func(r *Record) { r.Outside = true }).Attempt
		}, nil, "outside the sandbox"},
		{"damaged record", func(t *testing.T, dir string) string {
			id := "00000000000000bb"
			if err := os.WriteFile(recordPath(dir, id), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
			return id
		}, nil, "damaged"},
		{"record of another version", func(t *testing.T, dir string) string {
			return record(t, dir, func(r *Record) { r.Version = recordVersion + 1 }).Attempt
		}, nil, "version"},
		{"record of a group without its birth time", func(t *testing.T, dir string) string {
			return record(t, dir, func(r *Record) { r.Group = liveService.pid() }).Attempt
		}, nil, "no process group"},
		{"record of an impossible group", func(t *testing.T, dir string) string {
			return record(t, dir, func(r *Record) { r.Group = 1 }).Attempt
		}, nil, "no process group"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			id := test.make(t, dir)
			if test.finder != nil {
				withFinder(t, test.finder, nil)
			}
			err := Settle(t.Context(), dir, []string{id})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Settle = %v, want an error with %q", err, test.want)
			}
			if _, statErr := os.Stat(recordPath(dir, id)); statErr != nil {
				t.Fatalf("the record is gone although nothing was settled: %v", statErr)
			}
			if !liveService.running() {
				t.Fatal("Settle touched a service that is not its own")
			}
		})
	}
}

func TestSettleWithoutAnythingToFindFailsClosedOnAnUnreadableProbe(t *testing.T) {
	dir := t.TempDir()
	r := record(t, dir, func(r *Record) { r.Marker = newMarker(t) })
	withFinder(t, nil, errors.New("sandbox support is missing"))
	if err := Settle(t.Context(), dir, []string{r.Attempt}); err == nil || !exists(dir, r) {
		t.Fatalf("Settle = %v, record kept = %v", err, exists(dir, r))
	}
	// A later probe that works resolves it without anybody's help.
	finder := &fakeFinder{}
	withFinder(t, finder, nil)
	if err := Settle(t.Context(), dir, []string{r.Attempt}); err != nil || exists(dir, r) || finder.left != 1 {
		t.Fatalf("Settle = %v, record kept = %v, searched %d times", err, exists(dir, r), finder.left)
	}
}

func TestSettleMakesMissingMarkerDirectoriesAgainAndKeepsThemInTheRecord(t *testing.T) {
	dir := t.TempDir()
	marker := newMarker(t)
	if err := os.Remove(marker.Writable); err != nil {
		t.Fatal(err)
	}
	r := record(t, dir, func(r *Record) { r.Marker = marker })
	// The first sweep fails after the directory was made again; the retry must
	// not take the new directory for a replacement.
	withFinder(t, &fakeFinder{err: errors.New("process list refused")}, nil)
	if err := Settle(t.Context(), dir, []string{r.Attempt}); err == nil || !exists(dir, r) {
		t.Fatalf("Settle = %v, record kept = %v", err, exists(dir, r))
	}
	saved, err := readRecord(dir, r.Attempt)
	if err != nil || saved.Marker.WritableID == marker.WritableID {
		t.Fatalf("the record names the old directory: %+v, %v", saved.Marker, err)
	}
	withFinder(t, &fakeFinder{}, nil)
	if err := Settle(t.Context(), dir, []string{r.Attempt}); err != nil || exists(dir, r) {
		t.Fatalf("Settle = %v, record kept = %v", err, exists(dir, r))
	}
}

// remake puts another directory in the place of path. The old one keeps its
// inode meanwhile, so the new one has a different identity.
func remake(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	old := path + "-old"
	if err := os.Rename(path, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(old); err != nil {
		t.Fatal(err)
	}
}

// The writers of one runtime share a protected directory. macOS removes it
// from /tmp after three days, and the next start, or the settling of another
// record, makes it again. Every older record must still settle.
func TestSettleTakesASharedProtectedDirectoryThatWasMadeAgain(t *testing.T) {
	dir := t.TempDir()
	first := newMarker(t)
	second := newMarker(t)
	second.Protected, second.ProtectedID = first.Protected, first.ProtectedID
	records := []Record{}
	for i, marker := range []*Marker{first, second} {
		records = append(records, record(t, dir, func(r *Record) { r.Attempt, r.Marker = fmt.Sprintf("%016x", i+1), marker }))
	}
	if err := os.Remove(first.Protected); err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		withFinder(t, &fakeFinder{}, nil)
		if err := Settle(t.Context(), dir, []string{r.Attempt}); err != nil || exists(dir, r) {
			t.Fatalf("Settle = %v, record kept = %v", err, exists(dir, r))
		}
	}
}

// A Copilot CLI writer closes its runtime directory (mode 0500) while it runs,
// and a crash leaves it closed. macOS removes the empty protected directory
// from /tmp after three days; the settling makes it again in the closed
// directory and closes that again.
func TestSettleMakesAMissingProtectedDirectoryAgainInAClosedRuntimeDirectory(t *testing.T) {
	dir := t.TempDir()
	marker := newMarker(t)
	root := filepath.Dir(marker.Protected)
	r := record(t, dir, func(r *Record) { r.Marker = marker })
	if err := os.Remove(marker.Protected); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })
	withFinder(t, &fakeFinder{}, nil)

	if err := Settle(t.Context(), dir, []string{r.Attempt}); err != nil || exists(dir, r) {
		t.Fatalf("Settle = %v, record kept = %v", err, exists(dir, r))
	}
	if info, err := os.Lstat(marker.Protected); err != nil || !info.IsDir() {
		t.Errorf("protected = %v, %v; want it made again", info, err)
	}
	if info, err := os.Lstat(root); err != nil || info.Mode().Perm() != 0o500 {
		t.Errorf("the runtime directory = %v, %v; want mode 0500 again", info, err)
	}
}

func TestSettleDoesNotTakeAReplacedOrLinkedMarkerDirectoryForTheAttempts(t *testing.T) {
	finder := &fakeFinder{}
	withFinder(t, finder, nil)
	tests := []struct {
		name   string
		change func(t *testing.T, m *Marker)
		want   string
	}{
		{"writable replaced by another directory", func(t *testing.T, m *Marker) {
			remake(t, m.Writable, 0o700)
		}, "replaced"},
		{"protected replaced by a directory others may use", func(t *testing.T, m *Marker) {
			remake(t, m.Protected, 0o755)
		}, "replaced"},
		{"protected replaced by a directory in use", func(t *testing.T, m *Marker) {
			remake(t, m.Protected, 0o700)
			if err := os.WriteFile(filepath.Join(m.Protected, "file"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}, "replaced"},
		{"protected replaced by a link", func(t *testing.T, m *Marker) {
			if err := os.Remove(m.Protected); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(t.TempDir(), m.Protected); err != nil {
				t.Fatal(err)
			}
		}, "not a directory of this user"},
		{"replaced by a link", func(t *testing.T, m *Marker) {
			if err := os.Remove(m.Writable); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(t.TempDir(), m.Writable); err != nil {
				t.Fatal(err)
			}
		}, "not a directory of this user"},
		{"a link above it", func(t *testing.T, m *Marker) {
			root := filepath.Dir(m.Writable)
			moved := root + "-moved"
			if err := os.Rename(root, moved); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(moved, root); err != nil {
				t.Fatal(err)
			}
		}, "canonical"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			marker := newMarker(t)
			r := record(t, dir, func(r *Record) { r.Marker = marker })
			test.change(t, marker)
			err := Settle(t.Context(), dir, []string{r.Attempt})
			if err == nil || !strings.Contains(err.Error(), test.want) || !exists(dir, r) {
				t.Fatalf("Settle = %v, record kept = %v, want %q", err, exists(dir, r), test.want)
			}
		})
	}
	if finder.left != 0 {
		t.Fatalf("the sandbox was searched %d times by a name that is not the attempt's", finder.left)
	}
}

func TestSettleMakesNoDirectoryOutsideTheRuntimes(t *testing.T) {
	dir := t.TempDir()
	root := canonicalDir(t)
	marker := newMarker(t)
	marker.Writable = filepath.Join(root, "elsewhere", "w")
	marker.WritableID = "1:1"
	r := record(t, dir, func(r *Record) { r.Marker = marker })
	withFinder(t, &fakeFinder{}, nil)
	if err := Settle(t.Context(), dir, []string{r.Attempt}); err == nil || !exists(dir, r) {
		t.Fatalf("Settle = %v, record kept = %v", err, exists(dir, r))
	}
	if _, err := os.Stat(marker.Writable); err == nil {
		t.Fatal("a directory outside the runtimes' was made")
	}
}

func TestBeginRefusesAMarkerThatIsNoCanonicalDirectory(t *testing.T) {
	dir := t.TempDir()
	root := canonicalDir(t)
	real := filepath.Join(root, "real")
	for _, d := range []string{real, filepath.Join(real, "w"), filepath.Join(real, "p")} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Begin(dir, "fixture", &Marker{Writable: filepath.Join(link, "w"), Protected: filepath.Join(link, "p")}, false); err == nil {
		t.Fatal("Begin accepted a marker behind a link: the runtime would start on a name the kernel may judge differently")
	}
	if ids, _ := Pending(dir); len(ids) != 0 {
		t.Fatalf("a refused Begin left %v", ids)
	}
}

func TestACanceledCallerDoesNotReleaseWhatStillRuns(t *testing.T) {
	dir := t.TempDir()
	runtime := startChild(t, "exec /bin/sleep 600")
	r := record(t, dir, func(r *Record) { r.Group, r.Started = runtime.pid(), runtime.started(t) })
	killed := make(chan struct{})
	previousKill, previousAlive := probes.kill, probes.groupAlive
	probes.kill = func(int, int64) error { close(killed); return nil }
	probes.groupAlive = func(int) (bool, error) { return true, nil }
	t.Cleanup(func() { probes.kill, probes.groupAlive = previousKill, previousAlive })

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- Settle(ctx, dir, []string{r.Attempt}) }()
	<-killed
	cancel()
	if err := <-done; err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("Settle = %v, want the cancellation", err)
	}
	if !exists(dir, r) {
		t.Fatal("a caller that went away released the worktree")
	}
}

func TestTwoCallersSettleOneRecordOnce(t *testing.T) {
	dir := t.TempDir()
	runtime := startChild(t, "exec /bin/sleep 600")
	r := record(t, dir, func(r *Record) { r.Group, r.Started = runtime.pid(), runtime.started(t) })
	var mu sync.Mutex
	kills := 0
	previous := probes.kill
	probes.kill = func(group int, started int64) error {
		mu.Lock()
		kills++
		mu.Unlock()
		return previous(group, started)
	}
	t.Cleanup(func() { probes.kill = previous })

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() { defer wg.Done(); errs[i] = Settle(t.Context(), dir, []string{r.Attempt}) }()
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil || kills != 1 || exists(dir, r) {
		t.Fatalf("errors %v, kills %d, record kept %v", errs, kills, exists(dir, r))
	}
}

func TestAnAttemptTouchesOnlyItsOwnRecord(t *testing.T) {
	dir := t.TempDir()
	old, err := Begin(dir, "fixture", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	replacement, err := Begin(dir, "fixture", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if old.ID() == replacement.ID() {
		t.Fatal("two attempts have one name")
	}
	if err := old.Release(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(recordPath(dir, replacement.ID())); err != nil {
		t.Fatalf("the release of the old attempt removed the replacement's record: %v", err)
	}
	// A late result of the old attempt writes nothing.
	if err := old.SetOutside(true); err == nil {
		t.Fatal("a released attempt saved a record")
	}
	if _, err := os.Stat(recordPath(dir, old.ID())); err == nil {
		t.Fatal("a late call brought the old record back")
	}
	if ids, err := Pending(dir); err != nil || len(ids) != 1 || ids[0] != replacement.ID() {
		t.Fatalf("Pending = %v, %v", ids, err)
	}
}

func TestSettleOnlyLooksAtTheRecordsItWasGiven(t *testing.T) {
	dir := t.TempDir()
	first := record(t, dir, func(r *Record) {})
	live, err := Begin(dir, "fixture", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := Settle(t.Context(), dir, []string{first.Attempt}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(recordPath(dir, live.ID())); err != nil {
		t.Fatalf("a record that came later was settled: %v", err)
	}
}

func TestBeginSavesBeforeAnythingStartsAndFailsClosed(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "records")
	attempt, err := Begin(dir, "fixture", newMarker(t), true)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := readRecord(dir, attempt.ID())
	if err != nil || !saved.Starting || saved.Marker == nil || saved.Service.PID != os.Getpid() {
		t.Fatalf("record = %+v, %v", saved, err)
	}

	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Begin(filepath.Join(blocked, "records"), "fixture", nil, false); err == nil {
		t.Fatal("Begin succeeded where nothing can be saved: the runtime would start without a record")
	}
}

func TestStartNamesTheProcessBeforeItRuns(t *testing.T) {
	dir := t.TempDir()
	attempt, err := Begin(dir, "fixture", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	ran := filepath.Join(t.TempDir(), "ran")
	cmd := exec.Command("/bin/sh", "-c", `echo $$ > "$1"; exec /bin/sleep 600`, "runtime", ran)
	if err := attempt.Start(cmd); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); <-exited })
	waitForFile(t, ran)

	saved, err := readRecord(dir, attempt.ID())
	started, _ := probes.processStart(cmd.Process.Pid)
	if err != nil || saved.Starting || saved.Group != cmd.Process.Pid || saved.Started != started {
		t.Fatalf("record = %+v, %v; the process leads group %d, started %d", saved, err, cmd.Process.Pid, started)
	}

	// Settled by a later service, the record ends exactly this process.
	saved.Service = exitedService(t)
	if err := writeRecord(dir, saved); err != nil {
		t.Fatal(err)
	}
	if err := Settle(t.Context(), dir, []string{saved.Attempt}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("the recorded process still runs")
	}
}

func TestAStartThatCannotSaveTheProcessNeverRunsIt(t *testing.T) {
	dir := t.TempDir()
	attempt, err := Begin(dir, "fixture", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	// Saving the identity fails, as a full disk or a removed directory does.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	ran := filepath.Join(t.TempDir(), "ran")
	cmd := exec.Command("/bin/sh", "-c", `echo ran > "$1"`, "runtime", ran)
	if err := attempt.Start(cmd); err == nil {
		t.Fatal("Start succeeded without a record of the process")
	}
	_ = cmd.Wait()
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("the runtime ran although its identity was not saved")
	}
	// The record could not be removed either, so it stays and says that the
	// identity is unknown; a service that ended since may settle it.
	saved, err := readRecord(dir, attempt.ID())
	if err != nil || !saved.Starting {
		t.Fatalf("record = %+v, %v", saved, err)
	}
	saved.Service = exitedService(t)
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeRecord(dir, saved); err != nil {
		t.Fatal(err)
	}
	if err := Settle(t.Context(), dir, []string{saved.Attempt}); err != nil {
		t.Fatalf("Settle = %v: the gate proves that nothing ran once the service ended", err)
	}
}

func TestAFailedStartWithoutAProcessLeavesNoRecord(t *testing.T) {
	dir := t.TempDir()
	attempt, err := Begin(dir, "fixture", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	cmd.Dir = filepath.Join(t.TempDir(), "missing")
	if err := attempt.Start(cmd); err == nil {
		t.Fatal("Start succeeded in a directory that is missing")
	}
	if ids, err := Pending(dir); err != nil || len(ids) != 0 {
		t.Fatalf("Pending = %v, %v: nothing started, so nothing can still run", ids, err)
	}
}

func TestPendingReportsFilesOfAnotherBuild(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Pending(dir); err == nil || !strings.Contains(err.Error(), "notes.txt") {
		t.Fatalf("Pending = %v", err)
	}
	if ids, err := Pending(filepath.Join(dir, "missing")); err != nil || ids != nil {
		t.Fatalf("a worker without records: %v, %v", ids, err)
	}
}

func init() { leaderlessGrace = 50 * time.Millisecond }

func TestReleaseIfEndedNeedsEvidenceThatNothingRunsAfterClose(t *testing.T) {
	dir := t.TempDir()
	marker := newMarker(t)
	attempt, err := Begin(dir, "fixture", marker, true)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sleep", "600")
	if err := attempt.Start(cmd); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); <-exited })

	// An earlier sweep spared the runtime process, and the session closed
	// without it ending (as an OpenCode whose stop failed does): the sandbox
	// cannot be searched, so nothing is proved and the record stays.
	withFinder(t, &fakeFinder{err: errors.New("process list refused")}, nil)
	if err := attempt.ReleaseIfEnded(); err == nil || !attempt.Kept() {
		t.Fatalf("ReleaseIfEnded = %v, kept = %v", err, attempt.Kept())
	}
	if _, err := readRecord(dir, attempt.ID()); err != nil {
		t.Fatalf("the record is gone: %v", err)
	}

	// With the evidence the leader that is still the recorded one is ended,
	// and the record goes.
	withFinder(t, &fakeFinder{}, nil)
	if err := attempt.ReleaseIfEnded(); err != nil || attempt.Kept() {
		t.Fatalf("ReleaseIfEnded = %v, kept = %v", err, attempt.Kept())
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("the runtime process still runs")
	}
}

func TestReleaseIfEndedKeepsTheRecordWhileMembersOfTheGroupRun(t *testing.T) {
	dir := t.TempDir()
	attempt, err := Begin(dir, "fixture", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(canonicalDir(t), "ready")
	cmd := exec.Command("/bin/sh", "-c", "/bin/sleep 600 & echo $! > "+ready+"; exit 0")
	if err := attempt.Start(cmd); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	waitForFile(t, ready)
	data, _ := os.ReadFile(ready)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	member, _ := os.FindProcess(pid)
	t.Cleanup(func() { _ = member.Kill() })

	if err := attempt.ReleaseIfEnded(); err == nil || !attempt.Kept() {
		t.Fatalf("ReleaseIfEnded = %v, kept = %v: a member of the group is a process of the attempt", err, attempt.Kept())
	}
}

func TestReleaseIfEndedIgnoresACommandOutsideTheSandboxWhichTheSessionConfirmed(t *testing.T) {
	dir := t.TempDir()
	attempt, err := Begin(dir, "fixture", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := attempt.SetOutside(true); err != nil {
		t.Fatal(err)
	}
	if err := attempt.ReleaseIfEnded(); err != nil || attempt.Kept() {
		t.Fatalf("ReleaseIfEnded = %v, kept = %v", err, attempt.Kept())
	}
}

func TestPendingMarksForeignFilesApartFromAnUnreadableDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Pending(dir); !errors.Is(err, ErrForeignFiles) {
		t.Fatalf("Pending = %v", err)
	}
	file := filepath.Join(dir, "plain")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Pending(file); err == nil || errors.Is(err, ErrForeignFiles) {
		t.Fatalf("Pending of a file = %v: the records could not be listed, which is no foreign file", err)
	}
}

func TestAMissingMarkerDirectoryIsNotMadeThroughALinkedParent(t *testing.T) {
	root := canonicalDir(t)
	real := filepath.Join(root, "better-orchestrator-real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "better-orchestrator-link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	marker := newMarker(t)
	marker.Writable, marker.WritableID = filepath.Join(link, "writable"), "1:1"
	r := record(t, dir, func(r *Record) { r.Marker = marker })
	finder := &fakeFinder{}
	withFinder(t, finder, nil)
	err := Settle(t.Context(), dir, []string{r.Attempt})
	if err == nil || !strings.Contains(err.Error(), "canonical") || !exists(dir, r) {
		t.Fatalf("Settle = %v, record kept = %v", err, exists(dir, r))
	}
	if entries, _ := os.ReadDir(real); len(entries) != 0 {
		t.Fatalf("something was made through the link: %v", entries)
	}
	if finder.left != 0 {
		t.Fatal("the sandbox was searched by a name that leads through a link")
	}
}

func TestADirectoryThatAppearsWhereOneWasAbsentIsNotTaken(t *testing.T) {
	dir := t.TempDir()
	marker := newMarker(t)
	if err := os.Remove(marker.Writable); err != nil {
		t.Fatal(err)
	}
	r := record(t, dir, func(r *Record) { r.Marker = marker })
	// Someone wins the race for the name between the check and the making.
	beforeMake = func(path string) { _ = os.Mkdir(path, 0o700) }
	t.Cleanup(func() { beforeMake = func(string) {} })
	finder := &fakeFinder{}
	withFinder(t, finder, nil)

	err := Settle(t.Context(), dir, []string{r.Attempt})
	if err == nil || !strings.Contains(err.Error(), "appeared") || !exists(dir, r) {
		t.Fatalf("Settle = %v, record kept = %v", err, exists(dir, r))
	}
	saved, readErr := readRecord(dir, r.Attempt)
	if readErr != nil || saved.Marker.WritableID != marker.WritableID {
		t.Fatalf("the identity of the directory that appeared was stored: %+v, %v", saved.Marker, readErr)
	}
	if _, statErr := os.Stat(marker.Writable); statErr != nil {
		t.Fatal("the directory that appeared was removed")
	}
	if finder.left != 0 {
		t.Fatal("the sandbox was searched by the name of a directory that was put there")
	}
}
