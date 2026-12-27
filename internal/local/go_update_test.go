package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
	"golang.org/x/sys/unix"
)

const installedMainPackage = "github.com/jphwwu/better-orchestrator/cmd/better-orchestrator"

// delayedInstallation is a Go installation whose running service predates the
// identity route. The build that go install delivers answers no identity
// request until release.
type delayedInstallation struct{ delayedCheckout }

// buildInstalledMain builds the fake service as the main package go install
// delivers, the only one an update accepts.
func buildInstalledMain(t *testing.T, output string) {
	t.Helper()
	command, err := filepath.Abs(filepath.Join("..", "..", "cmd", "better-orchestrator"))
	if err != nil {
		t.Fatal(err)
	}
	fake, err := filepath.Abs(filepath.Join("testdata", "fakeservice", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	sources, err := filepath.Glob(filepath.Join(command, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	replace := map[string]string{}
	for _, source := range sources {
		replace[source] = ""
	}
	replace[filepath.Join(command, "main.go")] = fake
	data, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(t.TempDir(), "overlay.json")
	writeUpdateFixture(t, overlay, string(data))
	goBuild(t, "-buildvcs=true", "-overlay", overlay, "-o", output, "../../cmd/better-orchestrator")
}

func goBuild(t *testing.T, arguments ...string) {
	t.Helper()
	command := exec.CommandContext(t.Context(), "go", append([]string{"build"}, arguments...)...)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build the fake service: %v\n%s", err, output)
	}
}

// newDelayedInstallation starts the running service with oldService added to
// its environment.
func newDelayedInstallation(t *testing.T, oldService ...string) *delayedInstallation {
	t.Helper()
	state, tools := shortUpdateState(t), t.TempDir()
	installed := filepath.Join(state, "bin", "better-orchestrator")
	if err := os.Mkdir(filepath.Dir(installed), 0700); err != nil {
		t.Fatal(err)
	}
	// Without version control settings the previous build differs from the
	// installed one, as two releases do.
	goBuild(t, "-buildvcs=false", "-o", installed, "./testdata/fakeservice")
	built := filepath.Join(tools, "built")
	buildInstalledMain(t, built)
	writeUpdateFixture(t, filepath.Join(tools, "go"), "#!/bin/sh\n[ \"$1\" = install ] || exit 2\ncp '"+built+"' \"$GOBIN/better-orchestrator\"\n")
	t.Setenv("PATH", tools+string(os.PathListSeparator)+os.Getenv("PATH"))

	installation := &delayedInstallation{delayedCheckout{state: state, installed: installed, gate: filepath.Join(state, "recovered")}}
	stop := filepath.Join(state, "stop")
	for name, value := range map[string]string{
		stateDirectoryEnv:       state,
		"FAKE_READY_FILE":       installation.gate,
		"FAKE_STOP_FILE":        stop,
		"FAKE_WORKERS":          `{"workers":[]}`,
		"FAKE_SERVICE_BUILD_ID": "installed-service",
		"FAKE_SHUTDOWN_FILE":    "",
		"FAKE_FAILING_PACKAGE":  "",
		"FAKE_LOCK_GATE":        "",
		"FAKE_DROP_REPLIES":     "",
		alertsOffEnv:            "1",
	} {
		t.Setenv(name, value)
	}
	environment := append([]string{"FAKE_SERVICE_BUILD_ID=", "FAKE_STOP_FILE=" + stop}, oldService...)
	installation.oldExited = startCheckoutFixture(t, installed, state, environment...)
	t.Cleanup(func() {
		if err := os.WriteFile(stop, nil, 0600); err != nil {
			t.Error(err)
			return
		}
		waitCheckoutFixture(t, func() bool {
			active, err := serviceLockHeld(state)
			return err == nil && !active
		})
	})
	return installation
}

func (i *delayedInstallation) update(ctx context.Context, limit time.Duration, out io.Writer) error {
	return updateGoInstallation(ctx, i.state, i.installed, false, limit, out, nil)
}

// repeat runs the update again, as the user does after an unconfirmed one.
func (i *delayedInstallation) repeat(t *testing.T, limit time.Duration, out io.Writer) error {
	t.Helper()
	return i.update(t.Context(), limit, out)
}

// start runs a first update in the background until the test ends it.
func (i *delayedInstallation) start(ctx context.Context, out io.Writer) <-chan error {
	done := make(chan error, 1)
	go func() { done <- i.update(ctx, 30*time.Second, out) }()
	return done
}

func (i *delayedInstallation) pending(t *testing.T) bool {
	t.Helper()
	_, err := os.Stat(goServiceUpdatePath(i.state))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

func finishedUpdate(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(20 * time.Second):
		t.Fatal("the update did not end")
		return nil
	}
}

// One start survives an updater that is canceled, a second updater, a repeat
// that gets no answer, a lost reply and a repeat nobody hears. Only the repeat
// whose confirmation arrives ends the update.
func TestGoUpdateKeepsOneStartUntilItsConfirmationArrives(t *testing.T) {
	installation := newDelayedInstallation(t)
	t.Setenv("FAKE_DROP_REPLIES", "1")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var first strings.Builder
	done := installation.start(ctx, &first)
	pid := installation.waitForNewService(t)

	if err := installation.repeat(t, time.Second, io.Discard); err == nil || !strings.Contains(err.Error(), "another update is already running") {
		t.Fatalf("second updater = %v", err)
	}
	cancel()
	if err := finishedUpdate(t, done); !errors.Is(err, context.Canceled) || strings.Contains(first.String(), "is running") {
		t.Fatalf("canceled update = %v, output %q", err, &first)
	}

	var unanswered strings.Builder
	err := installation.repeat(t, 300*time.Millisecond, &unanswered)
	if !errors.Is(err, context.DeadlineExceeded) || unanswered.Len() != 0 || !installation.pending(t) {
		t.Fatalf("repeat without an answer = %v, output %q", err, &unanswered)
	}

	installation.release(t)
	if err := installation.repeat(t, 10*time.Second, closedReceiver{}); !errors.Is(err, io.ErrClosedPipe) || !installation.pending(t) {
		t.Fatalf("repeat without a receiver = %v, pending = %t", err, installation.pending(t))
	}
	var confirmed strings.Builder
	if err := installation.repeat(t, 10*time.Second, &confirmed); err != nil || !strings.Contains(confirmed.String(), fmt.Sprintf("(pid %d)", pid)) {
		t.Fatalf("repeat update = %v\n%s", err, &confirmed)
	}
	if err := installation.repeat(t, 10*time.Second, closedReceiver{}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("current build without a receiver = %v", err)
	}
	if launches := installation.launches(t); installation.pending(t) || len(launches) != 2 {
		t.Fatalf("pending = %t, launches = %q, want the old and one new service", installation.pending(t), launches)
	}
}

// A new build that exits while it starts is taken back: the previous
// executable and a service on it, which predates the identity route, return.
func TestGoUpdateRollsBackAFailedStartAndRestoresTheOlderService(t *testing.T) {
	installation := newDelayedInstallation(t)
	previous, err := os.Stat(installation.installed)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_FAILING_PACKAGE", installedMainPackage)

	var output strings.Builder
	err = installation.repeat(t, 30*time.Second, &output)

	installation.assertRolledBack(t, previous, err, output.String())
}

func (i *delayedInstallation) assertRolledBack(t *testing.T, previous os.FileInfo, err error, output string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "restored the previous binary and service") || strings.Contains(output, "is running") {
		t.Fatalf("failed start = %v, output %q", err, output)
	}
	restored, err := os.Stat(i.installed)
	if err != nil || !os.SameFile(previous, restored) {
		t.Fatalf("executable after rollback: %v, the previous file = %t", err, os.SameFile(previous, restored))
	}
	if _, err := RunningWorkers(t.Context(), i.state); err != nil {
		t.Fatalf("restored service: %v", err)
	}
	if launches := i.launches(t); i.pending(t) || len(launches) < 3 {
		t.Fatalf("pending = %t, launches = %q, want the old, the failed and the restored service", i.pending(t), launches)
	}
}

// A client's autostart can take the service lock before the updater's own
// start. The update then confirms that service and rolls nothing back.
func TestGoUpdateConfirmsTheServiceAnotherClientStartedFirst(t *testing.T) {
	installation := newDelayedInstallation(t)
	installation.release(t)
	lockGate := filepath.Join(installation.state, "lock-gate")
	t.Setenv("FAKE_LOCK_GATE", lockGate)
	var output strings.Builder
	done := installation.start(t.Context(), &output)
	waitCheckoutFixture(t, func() bool { return len(installation.launches(t)) == 2 })

	startCheckoutFixture(t, installation.installed, installation.state, "FAKE_LOCK_GATE=")
	winner, err := coordinatorPeerPID(t.Context(), installation.state)
	if err != nil {
		t.Fatal(err)
	}
	writeUpdateFixture(t, lockGate, "")

	if err := finishedUpdate(t, done); err != nil || !strings.Contains(output.String(), fmt.Sprintf("(pid %d)", winner)) {
		t.Fatalf("update = %v, output %q, want pid %d", err, &output, winner)
	}
	if launches := installation.launches(t); installation.pending(t) || len(launches) != 3 {
		t.Fatalf("pending = %t, launches = %q, want the old, the updater's and the client's service", installation.pending(t), launches)
	}
}

// assertKeptInstalled expects a repeat whose start failed to have restored
// nothing: the installed build stays, its record stays pending and the error
// names what the user needs.
func (i *delayedInstallation) assertKeptInstalled(t *testing.T, previous os.FileInfo, err error, output string) {
	t.Helper()
	backup := i.installed + ".previous"
	for _, named := range []string{backup, goServiceUpdatePath(i.state), filepath.Join(i.state, "service.log")} {
		if err == nil || !strings.Contains(err.Error(), named) {
			t.Fatalf("failed repeat = %v, want it to name %s", err, named)
		}
	}
	installed, statErr := os.Stat(i.installed)
	if statErr != nil || os.SameFile(previous, installed) || strings.Contains(output, "is running") {
		t.Fatalf("executable after a failed repeat: %v, the previous one returned, output %q", statErr, output)
	}
	kept, statErr := os.Stat(backup)
	if statErr != nil || !os.SameFile(previous, kept) || !i.pending(t) {
		t.Fatalf("backup: %v, pending = %t", statErr, i.pending(t))
	}
}

// A start whose confirmation nobody received has served all the same. When a
// repeat finds it gone and the build does not start, the previous build must
// not come back: it may not run on the state the new one has migrated.
func TestGoUpdateRepeatKeepsABuildThatHasServed(t *testing.T) {
	installation := newDelayedInstallation(t)
	previous, err := os.Stat(installation.installed)
	if err != nil {
		t.Fatal(err)
	}
	installation.release(t)
	if err := installation.repeat(t, 30*time.Second, closedReceiver{}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("update without a receiver = %v", err)
	}
	served, err := coordinatorPeerPID(t.Context(), installation.state)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(served, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitCheckoutFixture(t, func() bool { return errors.Is(syscall.Kill(served, 0), syscall.ESRCH) })

	t.Setenv("FAKE_FAILING_PACKAGE", installedMainPackage)
	var output strings.Builder
	err = installation.repeat(t, 30*time.Second, &output)

	installation.assertKeptInstalled(t, previous, err, output.String())
	if launches := installation.launches(t); len(launches) != 3 {
		t.Fatalf("launches = %q, want the old, the served and the failed service", launches)
	}

	t.Setenv("FAKE_FAILING_PACKAGE", "")
	var confirmed strings.Builder
	if err := installation.repeat(t, 30*time.Second, &confirmed); err != nil || !strings.Contains(confirmed.String(), "is running") || installation.pending(t) {
		t.Fatalf("repeat after the cause is gone = %v, output %q", err, &confirmed)
	}
}

// The updater leaves while the new build still starts, and that start then
// ends. A repeat launches nothing while the service lock is held. Once nothing
// holds it, the repeat starts the installed build again and confirms it. It
// restores nothing when that fails, because it cannot tell whether the earlier
// start served.
func TestGoUpdateFinishesAStartThatEndedAfterTheUpdaterLeft(t *testing.T) {
	for _, broken := range []bool{true, false} {
		name := "the build starts"
		if broken {
			name = "the build fails again"
		}
		t.Run(name, func(t *testing.T) {
			installation := newDelayedInstallation(t)
			previous, err := os.Stat(installation.installed)
			if err != nil {
				t.Fatal(err)
			}
			lockGate := filepath.Join(installation.state, "lock-gate")
			t.Setenv("FAKE_LOCK_GATE", lockGate)
			installation.release(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := installation.start(ctx, io.Discard)
			waitCheckoutFixture(t, func() bool { return len(installation.launches(t)) == 2 })
			cancel()
			if err := finishedUpdate(t, done); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled update = %v", err)
			}
			first, _, _ := strings.Cut(installation.launches(t)[1], " ")
			pid, err := strconv.Atoi(first)
			if err != nil {
				t.Fatal(err)
			}
			if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			waitCheckoutFixture(t, func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) })

			lock, err := acquireServiceLock(installation.state, 0)
			if err != nil {
				t.Fatal(err)
			}
			err = installation.repeat(t, 300*time.Millisecond, io.Discard)
			lock.Close()
			if !errors.Is(err, context.DeadlineExceeded) || !installation.pending(t) || len(installation.launches(t)) != 2 {
				t.Fatalf("repeat while the lock is held = %v, launches = %q", err, installation.launches(t))
			}

			writeUpdateFixture(t, lockGate, "")
			if broken {
				t.Setenv("FAKE_FAILING_PACKAGE", installedMainPackage)
			}
			var output strings.Builder
			err = installation.repeat(t, 30*time.Second, &output)
			if broken {
				installation.assertKeptInstalled(t, previous, err, output.String())
				return
			}
			if err != nil || !strings.Contains(output.String(), "is running") || installation.pending(t) || len(installation.launches(t)) != 3 {
				t.Fatalf("repeat update = %v, output %q, launches = %q", err, &output, installation.launches(t))
			}
		})
	}
}

// Without a shared service a client's autostart can begin after the idle check.
// It runs the previous build, so the executable stays until no start holds the
// lock.
func TestGoUpdateKeepsTheExecutableWhileAClientStartsAService(t *testing.T) {
	dir := t.TempDir()
	executable := filepath.Join(dir, "better-orchestrator")
	candidate := filepath.Join(dir, "candidate")
	writeUpdateFixture(t, executable, "old binary")
	writeUpdateFixture(t, candidate, "new binary")
	lock, err := acquireServiceLock(dir, unix.O_CREAT)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	_, err = activateInstalledBuild(dir, candidate, goServiceUpdate{Executable: executable}, func() (ServiceIdentity, error) {
		t.Error("an update restarted a service another client is starting")
		return ServiceIdentity{}, nil
	}, func() error { return nil })

	if err == nil || !strings.Contains(err.Error(), "run the update again") {
		t.Fatalf("update beside a starting service = %v", err)
	}
	data, readErr := os.ReadFile(executable)
	if _, statErr := os.Stat(goServiceUpdatePath(dir)); readErr != nil || string(data) != "old binary" || !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("executable = %q, %v, pending record: %v", data, readErr, statErr)
	}
}

// Without a shared service an autostart that has not taken the lock yet is
// invisible to the update. When it wins against the updater's own start, the
// update stays unconfirmed: it takes nothing back and starts no further
// service until that one is gone.
func TestGoUpdateStaysUnconfirmedBesideAStartOfThePreviousBuild(t *testing.T) {
	installation := newDelayedInstallation(t)
	installation.release(t)
	pid, err := coordinatorPeerPID(t.Context(), installation.state)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	<-installation.oldExited
	if err := os.Remove(filepath.Join(installation.state, "launches")); err != nil {
		t.Fatal(err)
	}
	previousGate := filepath.Join(installation.state, "previous-gate")
	previous := installation.startPreviousService(t, previousGate, "FAKE_SERVICE_BUILD_ID=")
	ownGate := filepath.Join(installation.state, "own-gate")
	t.Setenv("FAKE_LOCK_GATE", ownGate)

	var output strings.Builder
	done := make(chan error, 1)
	go func() { done <- installation.update(t.Context(), 5*time.Second, &output) }()
	waitCheckoutFixture(t, func() bool { return len(installation.launches(t)) == 2 })
	writeUpdateFixture(t, previousGate, "")
	waitCheckoutFixture(t, func() bool {
		peer, err := coordinatorPeerPID(t.Context(), installation.state)
		return err == nil && peer == previous
	})
	writeUpdateFixture(t, ownGate, "")

	err = finishedUpdate(t, done)
	unconfirmed := func(err error, output string) {
		t.Helper()
		if !errors.Is(err, context.DeadlineExceeded) || strings.Contains(output, "is running") || !installation.pending(t) {
			t.Fatalf("update = %v, output %q, pending = %t", err, output, installation.pending(t))
		}
		if _, err := os.Stat(installation.installed + ".previous"); err != nil {
			t.Fatalf("the update took the new build back: %v", err)
		}
		if peer, err := coordinatorPeerPID(t.Context(), installation.state); err != nil || peer != previous || len(installation.launches(t)) != 2 {
			t.Fatalf("peer = %d, %v, launches = %q, want only the previous build's start to stay", peer, err, installation.launches(t))
		}
	}
	unconfirmed(err, output.String())
	var again strings.Builder
	err = installation.repeat(t, 300*time.Millisecond, &again)
	unconfirmed(err, again.String())

	if err := syscall.Kill(previous, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitCheckoutFixture(t, func() bool {
		active, err := serviceLockHeld(installation.state)
		return err == nil && !active
	})
	var finished strings.Builder
	if err := installation.repeat(t, 10*time.Second, &finished); err != nil || !strings.Contains(finished.String(), "is running") {
		t.Fatalf("update after the previous build ended = %v\n%s", err, &finished)
	}
	if launches := installation.launches(t); installation.pending(t) || len(launches) != 3 {
		t.Fatalf("pending = %t, launches = %q, want one start of the new build", installation.pending(t), launches)
	}
}

// After a rollback a client can start the restored executable before the
// updater does. That service counts as restored; one on the failed build does
// not.
func TestGoUpdateRestoreConfirmsTheServiceAClientStarted(t *testing.T) {
	installation := newDelayedInstallation(t)
	failed := buildinfo.Build{Version: "failed"}

	err := restorePreviousService(t.Context(), installation.state, installation.installed, failed, 10*time.Second)

	if err != nil || len(installation.launches(t)) != 1 {
		t.Fatalf("restore beside the client's service = %v, launches = %q", err, installation.launches(t))
	}
}

// stopOldService ends the running service, so that a restore finds none.
func (i *delayedInstallation) stopOldService(t *testing.T) {
	t.Helper()
	pid, err := coordinatorPeerPID(t.Context(), i.state)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	<-i.oldExited
}

// The restored executable's start can lose the service lock to a client's. The
// restore then confirms that service instead of counting its own as failed.
func TestGoUpdateRestoreConfirmsTheClientThatTookTheLockFirst(t *testing.T) {
	installation := newDelayedInstallation(t)
	installation.stopOldService(t)
	lockGate := filepath.Join(installation.state, "lock-gate")
	t.Setenv("FAKE_LOCK_GATE", lockGate)
	done := make(chan error, 1)
	go func() {
		done <- restorePreviousService(t.Context(), installation.state, installation.installed, buildinfo.Build{Version: "failed"}, 30*time.Second)
	}()
	waitCheckoutFixture(t, func() bool { return len(installation.launches(t)) == 2 })

	startCheckoutFixture(t, installation.installed, installation.state, "FAKE_LOCK_GATE=")
	writeUpdateFixture(t, lockGate, "")

	if err := finishedUpdate(t, done); err != nil {
		t.Fatalf("restore that lost the lock = %v", err)
	}
}

// A start that holds the service lock and does not answer yet is waited for.
// The restore starts no second service beside it.
func TestGoUpdateRestoreStartsNothingWhileAStartHoldsTheLock(t *testing.T) {
	installation := newDelayedInstallation(t)
	installation.stopOldService(t)
	lock, err := acquireServiceLock(installation.state, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	err = restorePreviousService(t.Context(), installation.state, installation.installed, buildinfo.Build{Version: "failed"}, 300*time.Millisecond)

	if !errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "launched pid") || len(installation.launches(t)) != 1 {
		t.Fatalf("restore beside a starting service = %v, launches = %q", err, installation.launches(t))
	}
}

// The update is canceled when the service is asked a second time. The first
// answer has been rejected by then, however slow the machine is.
func TestGoUpdateRestoreRejectsAServiceOnTheFailedBuild(t *testing.T) {
	dir := shortUpdateState(t)
	executable := filepath.Join(dir, "installed")
	failed := buildinfo.Build{Version: "failed"}
	if err := writeServicePID(dir); err != nil {
		t.Fatal(err)
	}
	writeUpdateFixture(t, ServiceExecutablePath(dir), executable)
	listener, err := listen(dir, coordinator)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var asked atomic.Int32
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if asked.Add(1) == 2 {
			cancel()
		}
		writeJSON(w, http.StatusOK, ServiceIdentity{PID: os.Getpid(), Build: failed})
	})}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()

	err = restorePreviousService(ctx, dir, executable, failed, time.Minute)

	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "still runs the failed build") {
		t.Fatalf("restore beside the failed build = %v", err)
	}
}
