package runtimeowner

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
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

func newMarker(t *testing.T) *Marker {
	t.Helper()
	root := t.TempDir()
	marker := &Marker{Writable: filepath.Join(root, "writable"), Protected: filepath.Join(root, "protected")}
	for _, dir := range []string{marker.Writable, marker.Protected} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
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

func TestSettleEndsAGroupMemberThatOutlivedItsLeader(t *testing.T) {
	dir := t.TempDir()
	ready := filepath.Join(t.TempDir(), "ready")
	leader := startChild(t, "/bin/sleep 600 & echo $! > "+ready+"; exit 0")
	<-leader.exited
	waitForFile(t, ready)
	r := record(t, dir, func(r *Record) { r.Group, r.Started = leader.pid(), 5 })
	// The leader is gone, so its start time cannot be compared: the members
	// are the recorded group's, since the kernel does not reuse its number.
	if err := Settle(t.Context(), dir, []string{r.Attempt}); err != nil {
		t.Fatalf("Settle = %v", err)
	}
	if !groupGone(leader.pid()) {
		t.Fatal("a member of the recorded group still runs")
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

func groupGone(group int) bool { return probes.groupGone(group) }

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

func TestSettleRecreatesMissingMarkerDirectoriesInsideTheRuntimeDirectories(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(t.TempDir(), "better-orchestrator-fixture-1")
	marker := &Marker{Writable: filepath.Join(root, "sandbox"), Protected: filepath.Join(root, "escalated")}
	r := record(t, dir, func(r *Record) { r.Marker = marker })
	withFinder(t, &fakeFinder{}, nil)
	if err := Settle(t.Context(), dir, []string{r.Attempt}); err != nil {
		t.Fatalf("Settle = %v", err)
	}

	outside := &Marker{Writable: filepath.Join(t.TempDir(), "elsewhere", "w"), Protected: filepath.Join(t.TempDir(), "elsewhere", "p")}
	r = record(t, dir, func(r *Record) { r.Marker = outside })
	if err := Settle(t.Context(), dir, []string{r.Attempt}); err == nil || !exists(dir, r) {
		t.Fatalf("Settle = %v, record kept = %v: a directory that is none of the runtimes' is not made", err, exists(dir, r))
	}
	if _, err := os.Stat(outside.Writable); err == nil {
		t.Fatal("a directory outside the runtimes' was made")
	}
}

func TestACanceledCallerDoesNotReleaseWhatStillRuns(t *testing.T) {
	dir := t.TempDir()
	runtime := startChild(t, "exec /bin/sleep 600")
	r := record(t, dir, func(r *Record) { r.Group, r.Started = runtime.pid(), runtime.started(t) })
	killed := make(chan struct{})
	previousKill, previousGone := probes.kill, probes.groupGone
	probes.kill = func(int) error { close(killed); return nil }
	probes.groupGone = func(int) bool { return false }
	t.Cleanup(func() { probes.kill, probes.groupGone = previousKill, previousGone })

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
	probes.kill = func(group int) error { mu.Lock(); kills++; mu.Unlock(); return previous(group) }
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
