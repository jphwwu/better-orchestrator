package local

import (
	"context"
	debugbuild "debug/buildinfo"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
	"golang.org/x/sys/unix"
)

const checkoutFixtureBuildID = "fixture-build-id"

func fakeCheckoutBuild(t *testing.T, installed string) string {
	t.Helper()
	fake := filepath.Join(t.TempDir(), "fakeservice")
	flags := "-X github.com/jphwwu/better-orchestrator/internal/local.checkoutBuildID=" + checkoutFixtureBuildID
	if output, err := exec.CommandContext(t.Context(), "go", "build", "-ldflags", flags, "-o", fake, "./testdata/fakeservice").CombinedOutput(); err != nil {
		t.Fatalf("build the fake service: %v\n%s", err, output)
	}
	copyCheckoutFixture(t, fake, installed)
	goDir := t.TempDir()
	build := "#!/bin/sh\n" +
		"if [ \"$1 $2\" = \"tool buildid\" ]; then echo fixture-build-id; exit 0; fi\n" +
		"while [ $# -gt 0 ]; do [ \"$1\" = -o ] && out=$2; shift; done\n" +
		"cp '" + fake + "' \"$out\"\n"
	if err := os.WriteFile(filepath.Join(goDir, "go"), []byte(build), 0700); err != nil {
		t.Fatal(err)
	}
	fakeSigningTools(t, goDir)
	return goDir
}

func copyCheckoutFixture(t *testing.T, from, to string) {
	t.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, data, 0700); err != nil {
		t.Fatal(err)
	}
}

func shortUpdateState(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "bo-checkout-update-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func startCheckoutFixture(t *testing.T, installed, state string, env ...string) <-chan struct{} {
	t.Helper()
	service := exec.Command(installed, "serve")
	service.Env = append(os.Environ(), stateDirectoryEnv+"="+state, "FAKE_READY_FILE=", "FAKE_STOP_FILE=")
	service.Env = append(service.Env, env...)
	if err := service.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = service.Wait(); close(exited) }()
	t.Cleanup(func() { _ = service.Process.Kill(); <-exited })
	waitCheckoutFixture(t, func() bool {
		_, err := RunningWorkers(t.Context(), state)
		return err == nil
	})
	return exited
}

func waitCheckoutFixture(t *testing.T, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ready() {
		if !time.Now().Before(deadline) {
			t.Fatal("checkout fixture did not reach the expected state")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestCheckoutUpdateJoinsTheSameDelayedServiceAfterTimeout(t *testing.T) {
	testCheckoutUpdateJoinsDelayedService(t, false)
}

func TestCheckoutUpdateFinishesRestartAfterCancellation(t *testing.T) {
	testCheckoutUpdateJoinsDelayedService(t, true)
}

// delayedCheckout is a checkout whose running service is an older one and whose
// new build answers no identity request until release.
type delayedCheckout struct {
	state, installed, candidate string
	gate, shutdown              string
	oldExited                   <-chan struct{}
}

// newDelayedCheckout starts the older service with oldService added to its
// environment. A shutdown file keeps it from ending until that is released.
func newDelayedCheckout(t *testing.T, shutdown bool, oldService ...string) *delayedCheckout {
	t.Helper()
	root, state := scriptCheckout(t), shortUpdateState(t)
	installed := filepath.Join(root, "bin", "better-orchestrator")
	goDir := fakeCheckoutBuild(t, installed)
	candidate := filepath.Join(root, "bin", "candidate")
	copyCheckoutFixture(t, installed, candidate)
	t.Setenv("PATH", goDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(stateDirectoryEnv, state)
	checkout := &delayedCheckout{state: state, installed: installed, candidate: candidate, gate: filepath.Join(state, "recovered")}
	stop := filepath.Join(state, "stop")
	t.Setenv("FAKE_READY_FILE", checkout.gate)
	t.Setenv("FAKE_STOP_FILE", stop)
	t.Setenv("FAKE_WORKERS", `{"workers":[]}`)
	t.Setenv("FAKE_SERVICE_BUILD_ID", checkoutFixtureBuildID)
	t.Setenv("FAKE_SHUTDOWN_FILE", "")
	t.Setenv(alertsOffEnv, "1")
	if shutdown {
		checkout.shutdown = filepath.Join(state, "shutdown")
	}
	checkout.oldExited = startCheckoutFixture(t, installed, state, append([]string{"FAKE_SHUTDOWN_FILE=" + checkout.shutdown}, oldService...)...)
	t.Cleanup(func() {
		if checkout.shutdown != "" {
			_ = os.WriteFile(checkout.shutdown+".release", nil, 0600)
		}
		if err := os.WriteFile(stop, nil, 0600); err != nil {
			t.Error(err)
			return
		}
		waitCheckoutFixture(t, func() bool {
			active, err := serviceLockHeld(state)
			return err == nil && !active
		})
	})
	return checkout
}

// release lets the new service answer.
func (c *delayedCheckout) release(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(c.gate, nil, 0600); err != nil {
		t.Fatal(err)
	}
}

// launches returns one "PID start-nanoseconds" line for each service start.
func (c *delayedCheckout) launches(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(c.state, "launches"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// waitForNewService waits until the second start owns the coordinator socket
// and returns its PID.
func (c *delayedCheckout) waitForNewService(t *testing.T) int {
	t.Helper()
	var pid int
	waitCheckoutFixture(t, func() bool {
		data, err := os.ReadFile(filepath.Join(c.state, "launches"))
		if err != nil {
			return false
		}
		launches := strings.Split(strings.TrimSpace(string(data)), "\n")
		if len(launches) != 2 {
			return false
		}
		first, _, _ := strings.Cut(launches[1], " ")
		started, err := strconv.Atoi(first)
		if err != nil {
			return false
		}
		peer, err := coordinatorPeerPID(t.Context(), c.state)
		pid = started
		return err == nil && peer == started
	})
	return pid
}

// repeat runs the update again, as the user does after an unconfirmed one. It
// must join the start that is under way.
func (c *delayedCheckout) repeat(t *testing.T, limit time.Duration, out io.Writer) error {
	t.Helper()
	return activateCheckoutBuild(t.Context(), c.state, c.candidate, c.installed, checkoutFixtureBuildID, false, limit, out,
		func(context.Context, io.Writer) error {
			t.Error("a repeat updater reached the history check")
			return errors.New("unexpected history check")
		})
}

func testCheckoutUpdateJoinsDelayedService(t *testing.T, cancelRestart bool) {
	t.Helper()
	checkout := newDelayedCheckout(t, cancelRestart, "FAKE_SERVICE_BUILD_ID=previous-build")
	state, installed, candidate := checkout.state, checkout.installed, checkout.candidate
	gate, shutdown, exited := checkout.gate, checkout.shutdown, checkout.oldExited

	checked, allowInstall := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-allowInstall:
		default:
			close(allowInstall)
		}
	})
	check := func(ctx context.Context, out io.Writer) error {
		close(checked)
		<-allowInstall
		return nil
	}
	var firstOutput strings.Builder
	first := make(chan error, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	limit := 300 * time.Millisecond
	wantErr := context.DeadlineExceeded
	if cancelRestart {
		limit = 10 * time.Second
		wantErr = context.Canceled
	}
	go func() {
		first <- activateCheckoutBuild(ctx, state, candidate, installed, checkoutFixtureBuildID, false, limit, &firstOutput, check)
	}()
	select {
	case <-checked:
	case err := <-first:
		t.Fatalf("update did not reach the history check: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("update did not reach the history check")
	}
	noCheck := func(context.Context, io.Writer) error {
		t.Error("a concurrent or repeat updater reached the history check")
		return errors.New("unexpected history check")
	}
	if err := activateCheckoutBuild(t.Context(), state, candidate, installed, checkoutFixtureBuildID, false, time.Second, io.Discard, noCheck); err == nil ||
		!strings.Contains(err.Error(), "another update is already running") {
		t.Fatalf("concurrent update = %v", err)
	}
	close(allowInstall)
	if cancelRestart {
		waitCheckoutFixture(t, func() bool {
			_, err := os.Stat(shutdown)
			return err == nil
		})
		cancel()
		select {
		case err := <-first:
			t.Fatalf("update returned before the old service released its lock: %v", err)
		case <-time.After(200 * time.Millisecond):
		}
		if err := os.WriteFile(shutdown+".release", nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case err := <-first:
		if !errors.Is(err, wantErr) || !strings.Contains(err.Error(), "readiness unconfirmed") ||
			strings.Contains(firstOutput.String(), "runs the new build") {
			t.Fatalf("before recovery: %v\n%s", err, &firstOutput)
		}
		t.Log(firstOutput.String())
	case <-time.After(10 * time.Second):
		t.Fatal("the first updater did not finish")
	}
	if cancelRestart {
		select {
		case <-exited:
		case <-time.After(10 * time.Second):
			t.Fatal("the old service did not exit")
		}
	}
	select {
	case <-exited:
	default:
		t.Fatal("the old service did not exit")
	}
	waitCheckoutFixture(t, func() bool {
		peer, err := coordinatorPeerPID(t.Context(), state)
		return err == nil && peer != 0
	})
	before, err := os.ReadFile(filepath.Join(state, "launches"))
	launches := strings.Split(strings.TrimSpace(string(before)), "\n")
	if err != nil || len(launches) != 2 {
		t.Fatalf("launches before recovery = %q, %v", before, err)
	}
	oldPID, _, _ := strings.Cut(launches[0], " ")
	newPID, began, ok := strings.Cut(launches[1], " ")
	started, err := strconv.ParseInt(began, 10, 64)
	if !ok || err != nil || oldPID == newPID {
		t.Fatalf("expected a distinct new process in %q", before)
	}
	requested := time.Now()
	if err := os.WriteFile(gate, nil, 0600); err != nil {
		t.Fatal(err)
	}
	var again strings.Builder
	if err := activateCheckoutBuild(t.Context(), state, candidate, installed, checkoutFixtureBuildID, false, 5*time.Second, &again, noCheck); err != nil ||
		!strings.Contains(again.String(), "pid "+newPID) {
		t.Fatalf("repeat update = %v\n%s", err, &again)
	}
	t.Logf("Service start to valid response: %s", time.Since(time.Unix(0, started)))
	t.Logf("Recovery release to valid response: %s", time.Since(requested))
	warm := time.Now()
	identity, err := updateServiceIdentity(t.Context(), clientForDirectory(state, coordinator))
	if err != nil || identity.BuildID != checkoutFixtureBuildID || strconv.Itoa(identity.PID) != newPID {
		t.Fatalf("warm response = %+v, %v", identity, err)
	}
	t.Logf("Warm identity response: %s", time.Since(warm))
	if after, err := os.ReadFile(filepath.Join(state, "launches")); err != nil || string(after) != string(before) {
		t.Fatalf("repeat update launched another process: %q, %v", after, err)
	}
}

// The updater passes the new service's answer on to its caller. Whether it is
// killed while it waits or nobody reads its output, the start stays, nothing
// counts as confirmed, and later updates join that one start.
func TestCheckoutUpdateAbandonedWhileWaitingLeavesOneStartToConfirm(t *testing.T) {
	for _, killed := range []bool{true, false} {
		name := "nobody reads the output"
		if killed {
			name = "updater killed"
		}
		t.Run(name, func(t *testing.T) {
			checkout := newDelayedCheckout(t, false, "FAKE_SERVICE_BUILD_ID=previous-build")
			read, write, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer read.Close()
			updater := exec.Command(checkout.candidate, "serve", "--activate-checkout-build", checkout.installed, "false")
			updater.Stdout = write
			updater.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			err = updater.Start()
			write.Close()
			if err != nil {
				t.Fatal(err)
			}
			ended := make(chan error, 1)
			go func() { ended <- updater.Wait() }()
			t.Cleanup(func() { _ = updater.Process.Kill() })
			pid := checkout.waitForNewService(t)

			// Another client waits on the same delayed service throughout.
			type answer struct {
				identity ServiceIdentity
				err      error
			}
			other := make(chan answer, 1)
			go func() {
				identity, err := clientForDirectory(checkout.state, coordinator).ServiceIdentity(t.Context())
				other <- answer{identity, err}
			}()

			if killed {
				if err := syscall.Kill(-updater.Process.Pid, syscall.SIGKILL); err != nil {
					t.Fatal(err)
				}
				output, err := io.ReadAll(read)
				if err != nil || strings.Contains(string(output), "runs the new build") {
					t.Fatalf("killed updater wrote %q, %v", output, err)
				}
				var unanswered strings.Builder
				err = checkout.repeat(t, 300*time.Millisecond, &unanswered)
				if !errors.Is(err, context.DeadlineExceeded) || unanswered.Len() != 0 {
					t.Fatalf("repeat before the answer = %v, output %q", err, &unanswered)
				}
			} else {
				read.Close()
				checkout.release(t)
			}
			select {
			case err := <-ended:
				if err == nil {
					t.Fatal("an updater nobody heard from ended as a success")
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the abandoned updater did not end")
			}
			checkout.release(t)

			select {
			case got := <-other:
				if got.err != nil || got.identity.PID != pid {
					t.Fatalf("the waiting client got %+v, %v; want pid %d", got.identity, got.err, pid)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the waiting client got no answer")
			}
			var again strings.Builder
			if err := checkout.repeat(t, 5*time.Second, &again); err != nil || !strings.Contains(again.String(), fmt.Sprintf("(pid %d)", pid)) {
				t.Fatalf("repeat update = %v\n%s", err, &again)
			}
			if err := checkout.repeat(t, 5*time.Second, closedReceiver{}); !errors.Is(err, io.ErrClosedPipe) {
				t.Fatalf("repeat without a receiver = %v", err)
			}
			if launches := checkout.launches(t); len(launches) != 2 {
				t.Fatalf("launches = %q, want the old and one new service", launches)
			}
		})
	}
}

// A service from before the identity route answers it with 404. The update
// replaces it and confirms only the new one, once that answers.
func TestCheckoutUpdateReplacesAServiceWithoutAnIdentityRoute(t *testing.T) {
	checkout := newDelayedCheckout(t, false, "FAKE_SERVICE_BUILD_ID=")
	var output strings.Builder
	done := make(chan error, 1)
	go func() {
		done <- activateCheckoutBuild(t.Context(), checkout.state, checkout.candidate, checkout.installed, checkoutFixtureBuildID, false, 30*time.Second, &output,
			func(context.Context, io.Writer) error { return nil })
	}()
	pid := checkout.waitForNewService(t)
	select {
	case err := <-done:
		t.Fatalf("update ended before the new service answered: %v\n%s", err, &output)
	case <-time.After(200 * time.Millisecond):
	}
	checkout.release(t)

	select {
	case err := <-done:
		if err != nil || !strings.Contains(output.String(), fmt.Sprintf("runs the new build (pid %d)", pid)) {
			t.Fatalf("update = %v\n%s", err, &output)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the update did not end")
	}
	if launches := checkout.launches(t); len(launches) != 2 {
		t.Fatalf("launches = %q, want the old and one new service", launches)
	}
}

func TestCheckoutReadinessRequiresTheIntendedBuildAndInstance(t *testing.T) {
	for _, response := range []struct {
		name string
		body string
	}{
		{"older route", ""},
		{"missing build ID", `{"pid":79}`},
		{"old build", `{"pid":79,"build_id":"previous-build"}`},
		{"old process", `{"pid":78,"build_id":"fixture-build-id"}`},
		{"malformed reply", `{"pid":`},
	} {
		t.Run(response.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				client := &Client{actor: coordinator, http: &http.Client{Transport: profileTestTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodGet || r.URL.Path != "/service" {
						t.Errorf("unexpected readiness action %s %s", r.Method, r.URL)
					}
					if response.body == "" {
						http.NotFound(w, r)
					} else {
						fmt.Fprint(w, response.body)
					}
				})}}}
				var output strings.Builder
				err := confirmCheckoutReadiness(t.Context(), "", client, nil, 79, checkoutFixtureBuildID, time.Second, nil, &output)
				if !errors.Is(err, context.DeadlineExceeded) || output.Len() != 0 {
					t.Fatalf("readiness = %v, output %q", err, &output)
				}
			})
		})
	}
}

func TestCheckoutReadinessWaitsThroughAnEarlyReplyFromTheOldProcess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		recoverAt := time.Now().Add(250 * time.Millisecond)
		client := &Client{actor: coordinator, http: &http.Client{Transport: profileTestTransport{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if time.Now().Before(recoverAt) {
				fmt.Fprint(w, `{"pid":78,"build_id":"fixture-build-id"}`)
				return
			}
			fmt.Fprint(w, `{"pid":79,"build_id":"fixture-build-id"}`)
		})}}}
		var output strings.Builder
		err := confirmCheckoutReadiness(t.Context(), "", client, nil, 79, checkoutFixtureBuildID, time.Second, nil, &output)
		if err != nil || time.Now().Before(recoverAt) || !strings.Contains(output.String(), "new build (pid 79)") {
			t.Fatalf("readiness at %s = %v, output %q", time.Now(), err, &output)
		}
	})
}

func TestCheckoutReadinessChecksTheWinnerAfterChildExit(t *testing.T) {
	dir := t.TempDir()
	lock, err := acquireServiceLock(dir, unix.O_CREAT)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	for _, peer := range []int{80, 81} {
		t.Run(strconv.Itoa(peer), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				recoverAt := time.Now().Add(250 * time.Millisecond)
				client := &Client{actor: coordinator, http: &http.Client{Transport: profileTestTransport{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					if time.Now().Before(recoverAt) {
						fmt.Fprint(w, `{"pid":80,"build_id":"previous-build"}`)
						return
					}
					fmt.Fprint(w, `{"pid":80,"build_id":"fixture-build-id"}`)
				})}}}
				exited := make(chan error, 1)
				exited <- errors.New("service lock already held")
				var output strings.Builder
				servicePID := func(context.Context) (int, error) { return peer, nil }
				err := confirmCheckoutReadiness(t.Context(), dir, client, servicePID, 79, checkoutFixtureBuildID, time.Second, exited, &output)
				if peer == 80 {
					if err != nil || time.Now().Before(recoverAt) || !strings.Contains(output.String(), "new build (pid 80)") {
						t.Fatalf("winner readiness = %v, output %q", err, &output)
					}
				} else if !errors.Is(err, context.DeadlineExceeded) || output.Len() != 0 {
					t.Fatalf("mismatched socket peer = %v, output %q", err, &output)
				}
			})
		})
	}
}

func TestCheckoutReadinessReportsChildExitWithoutAReplacement(t *testing.T) {
	exitErr := errors.New("history recovery failed")
	exited := make(chan error, 1)
	exited <- exitErr
	client := &Client{actor: coordinator, http: &http.Client{Transport: profileTestTransport{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"pid":79,"build_id":"fixture-build-id"}`)
	})}}}
	var output strings.Builder
	err := confirmCheckoutReadiness(t.Context(), t.TempDir(), client, nil, 79, checkoutFixtureBuildID, time.Second, exited, &output)
	if !errors.Is(err, exitErr) || !strings.Contains(err.Error(), "See service.log") || output.Len() != 0 {
		t.Fatalf("child exit = %v, output %q", err, &output)
	}
}

func TestCheckoutReadinessDoesNotConfirmAnAbortedResponse(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := &Client{actor: coordinator, http: &http.Client{Transport: profileTestTransport{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		cancel()
		fmt.Fprint(w, `{"pid":79,"build_id":"fixture-build-id"}`)
	})}}}
	var output strings.Builder
	err := confirmCheckoutReadiness(ctx, "", client, nil, 79, checkoutFixtureBuildID, time.Second, nil, &output)
	if !errors.Is(err, context.Canceled) || output.Len() != 0 {
		t.Fatalf("aborted readiness response = %v, output %q", err, &output)
	}
}

func TestServiceIdentityInspectionLeavesAResultForDelivery(t *testing.T) {
	handler := finishedRequestService(t)
	ctx, cancel := context.WithCancel(t.Context())
	first := &Client{actor: coordinator, http: &http.Client{Transport: autostartProbe(func(r *http.Request) (*http.Response, error) {
		response, err := handlerTransport{handler}.RoundTrip(r)
		if response != nil {
			_ = response.Body.Close()
		}
		cancel()
		return nil, errors.Join(err, ctx.Err())
	})}}
	if _, err := first.ServiceIdentity(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("aborted identity response = %v", err)
	}
	second := &Client{actor: coordinator, http: &http.Client{Transport: handlerTransport{handler}}}
	if got, err := second.ServiceIdentity(t.Context()); err != nil || got.PID != os.Getpid() {
		t.Fatalf("identity = %+v, %v", got, err)
	}
	bundle := postDeliveryWait(t, handler, "?confirm=true")
	if bundle.Code != http.StatusOK || !strings.Contains(bundle.Body.String(), "request_one") ||
		strings.Contains(bundle.Body.String(), `"repeat":true`) {
		t.Fatalf("first delivery after two inspections = %d %s", bundle.Code, bundle.Body)
	}
}

// newIdleCheckout is a checkout without a running service: the installed
// binary is the previous build and the candidate the new one. Services started
// from then on report the new build ID unless a test sets another.
func newIdleCheckout(t *testing.T) *delayedCheckout {
	t.Helper()
	checkout := newDelayedCheckout(t, false)
	pid, err := coordinatorPeerPID(t.Context(), checkout.state)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	<-checkout.oldExited
	if err := os.Remove(filepath.Join(checkout.state, "launches")); err != nil {
		t.Fatal(err)
	}
	// Without version control settings the previous build differs from the
	// candidate, as two builds of a checkout do.
	goBuild(t, "-buildvcs=false", "-o", checkout.installed, "./testdata/fakeservice")
	checkout.release(t)
	return checkout
}

// autostart starts the installed binary the way a client does that cannot
// reach the coordinator socket, including its restarts.
func (c *delayedCheckout) autostart(t *testing.T) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		client := clientForDirectory(c.state, coordinator)
		done <- client.startSharedService(t.Context(), c.state, c.installed, io.Discard, (*exec.Cmd).Start)
	}()
	return done
}

// activate runs one update that finds the new build's history restorable.
func (c *delayedCheckout) activate(t *testing.T, limit time.Duration, out io.Writer) error {
	t.Helper()
	return activateCheckoutBuild(t.Context(), c.state, c.candidate, c.installed, checkoutFixtureBuildID, false, limit, out,
		func(context.Context, io.Writer) error { return nil })
}

// running reports the service that answers on the coordinator socket.
func (c *delayedCheckout) running(t *testing.T) ServiceIdentity {
	t.Helper()
	identity, err := updateServiceIdentity(t.Context(), clientForDirectory(c.state, coordinator))
	if err != nil {
		t.Fatal(err)
	}
	return identity
}

func fileBuild(t *testing.T, path string) buildinfo.Build {
	t.Helper()
	info, err := debugbuild.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return buildinfo.From(info)
}

// aroundIdleReservation runs before and after around the moment an update
// without a running service reserves the service lock.
func aroundIdleReservation(t *testing.T, before, after func()) {
	t.Helper()
	reserve := reserveIdleService
	t.Cleanup(func() { reserveIdleService = reserve })
	reserveIdleService = func(dir string) (*os.File, error) {
		before()
		lock, err := reserve(dir)
		after()
		return lock, err
	}
}

// A client's autostart takes the service lock after the last check and before
// the update reserves it. Nothing is replaced, and the next update takes over
// that older service, which has no identity route.
func TestCheckoutUpdateKeepsTheBuildWhenAnAutostartWinsTheSwap(t *testing.T) {
	checkout := newIdleCheckout(t)
	installed, err := os.Stat(checkout.installed)
	if err != nil {
		t.Fatal(err)
	}
	next := fileBuild(t, checkout.candidate)
	aroundIdleReservation(t, func() {
		t.Setenv("FAKE_SERVICE_BUILD_ID", "")
		if err := <-checkout.autostart(t); err != nil {
			t.Fatal(err)
		}
		t.Setenv("FAKE_SERVICE_BUILD_ID", checkoutFixtureBuildID)
	}, func() {})

	var output strings.Builder
	err = checkout.activate(t, 10*time.Second, &output)

	if err == nil || !strings.Contains(err.Error(), "cannot reserve the idle service") || strings.Contains(output.String(), "new build (pid") {
		t.Fatalf("update beside the autostart = %v\n%s", err, &output)
	}
	if kept, err := os.Stat(checkout.installed); err != nil || !os.SameFile(installed, kept) {
		t.Fatalf("installed binary after the refused update: %v", err)
	}
	if launches := checkout.launches(t); len(launches) != 1 {
		t.Fatalf("launches = %q, want only the client's service", launches)
	}

	var again strings.Builder
	if err := checkout.activate(t, 10*time.Second, &again); err != nil || !strings.Contains(again.String(), "runs the new build (pid") {
		t.Fatalf("next update = %v\n%s", err, &again)
	}
	if identity, launches := checkout.running(t), checkout.launches(t); identity.Build != next || len(launches) != 2 {
		t.Fatalf("running = %+v, launches = %q, want one new service on %s", identity, launches, next)
	}
}

// While the update holds the lock, a second updater is refused and an autostart
// of the previous build exits. The client's restart after the swap runs the new
// build, and no further start follows.
func TestCheckoutUpdateHoldsOffAnAutostartDuringTheSwap(t *testing.T) {
	checkout := newIdleCheckout(t)
	next := fileBuild(t, checkout.candidate)
	var autostarted <-chan error
	aroundIdleReservation(t, func() {}, func() {
		if err := checkout.activate(t, time.Second, io.Discard); err == nil || !strings.Contains(err.Error(), "another update is already running") {
			t.Fatalf("second updater during the swap = %v", err)
		}
		autostarted = checkout.autostart(t)
		// The second start proves that the first found the lock taken. The
		// client waits before a third one, so the swap ends ahead of it.
		waitCheckoutFixture(t, func() bool {
			data, err := os.ReadFile(filepath.Join(checkout.state, "launches"))
			if err != nil || strings.Count(string(data), "\n") < 2 {
				return false
			}
			last, _, _ := strings.Cut(strings.Split(string(data), "\n")[1], " ")
			pid, err := strconv.Atoi(last)
			return err == nil && errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
		})
	})

	var output strings.Builder
	if err := checkout.activate(t, 10*time.Second, &output); err != nil || strings.Contains(output.String(), "new build (pid") {
		t.Fatalf("update without a service = %v\n%s", err, &output)
	}
	if err := <-autostarted; err != nil {
		t.Fatal(err)
	}
	identity, launches := checkout.running(t), checkout.launches(t)
	if identity.Build != next || len(launches) != 3 {
		t.Fatalf("running = %+v, launches = %q, want two refused starts and one on %s", identity, launches, next)
	}

	copyCheckoutFixture(t, checkout.installed, checkout.candidate)
	var again strings.Builder
	if err := checkout.repeat(t, 10*time.Second, &again); err != nil || !strings.Contains(again.String(), fmt.Sprintf("(pid %d) already runs", identity.PID)) {
		t.Fatalf("repeat update = %v\n%s", err, &again)
	}
	if launches := checkout.launches(t); len(launches) != 3 {
		t.Fatalf("launches after the repeat = %q", launches)
	}
}

// startPreviousService starts the installed binary and returns before it has
// taken the service lock, which it does once gate exists.
func (c *delayedCheckout) startPreviousService(t *testing.T, gate string, env ...string) (pid int) {
	t.Helper()
	service := exec.Command(c.installed, "serve")
	service.Env = append(os.Environ(), "FAKE_LOCK_GATE="+gate)
	service.Env = append(service.Env, env...)
	if err := service.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = service.Wait(); close(exited) }()
	t.Cleanup(func() { _ = service.Process.Kill(); <-exited })
	waitCheckoutFixture(t, func() bool {
		_, err := os.Stat(filepath.Join(c.state, "launches"))
		return err == nil
	})
	return service.Process.Pid
}

// A start of the previous build that has not taken the lock yet is invisible to
// the update and serves afterwards. The update claims nothing about it, a probe
// it does not answer stops nothing, and the next update replaces it.
func TestCheckoutUpdateNamesNoBuildForAStartAlreadyUnderWay(t *testing.T) {
	for _, previous := range []struct {
		name    string
		buildID string
		silent  bool
	}{
		{"previous build that answers late", "previous-build", true},
		{"older build without an identity route", "", false},
	} {
		t.Run(previous.name, func(t *testing.T) {
			checkout := newIdleCheckout(t)
			next := fileBuild(t, checkout.candidate)
			gate, answer := filepath.Join(checkout.state, "lock-gate"), filepath.Join(checkout.state, "answer")
			if !previous.silent {
				answer = ""
			}
			pid := checkout.startPreviousService(t, gate, "FAKE_SERVICE_BUILD_ID="+previous.buildID, "FAKE_READY_FILE="+answer)

			var output strings.Builder
			if err := checkout.activate(t, 10*time.Second, &output); err != nil {
				t.Fatalf("update = %v\n%s", err, &output)
			}
			if !strings.Contains(output.String(), "A start already under way may still run the previous build") {
				t.Fatalf("update output = %q, want the unresolved start named", &output)
			}

			writeUpdateFixture(t, gate, "")
			waitCheckoutFixture(t, func() bool {
				_, err := RunningWorkers(t.Context(), checkout.state)
				return err == nil
			})
			copyCheckoutFixture(t, checkout.installed, checkout.candidate)
			if previous.silent {
				var unanswered strings.Builder
				err := checkout.activate(t, 300*time.Millisecond, &unanswered)
				if !errors.Is(err, context.DeadlineExceeded) || unanswered.Len() != 0 {
					t.Fatalf("repeat without an answer = %v, output %q", err, &unanswered)
				}
				if peer, err := coordinatorPeerPID(t.Context(), checkout.state); err != nil || peer != pid || len(checkout.launches(t)) != 1 {
					t.Fatalf("after the unanswered probe: peer %d, %v, launches = %q", peer, err, checkout.launches(t))
				}
				writeUpdateFixture(t, answer, "")
			}

			var again strings.Builder
			if err := checkout.activate(t, 10*time.Second, &again); err != nil || !strings.Contains(again.String(), "runs the new build (pid") {
				t.Fatalf("next update = %v\n%s", err, &again)
			}
			if identity, launches := checkout.running(t), checkout.launches(t); identity.PID == pid || identity.Build != next || len(launches) != 2 {
				t.Fatalf("running = %+v, launches = %q, want one new service on %s", identity, launches, next)
			}
		})
	}
}

// The note about a start under way belongs to the update's success, so an
// update nobody hears does not end as one. Repeating it delivers the note
// without starting or replacing anything.
func TestCheckoutUpdateWithoutAServiceFailsWhenItsOutcomeReachesNobody(t *testing.T) {
	checkout := newIdleCheckout(t)

	err := checkout.activate(t, 10*time.Second, closedReceiver{})

	if !errors.Is(err, io.ErrClosedPipe) || !strings.Contains(err.Error(), "Run the update again") {
		t.Fatalf("update without a receiver = %v", err)
	}
	copyCheckoutFixture(t, checkout.installed, checkout.candidate)
	installed, err := os.Stat(checkout.installed)
	if err != nil {
		t.Fatal(err)
	}
	var again strings.Builder
	if err := checkout.activate(t, 10*time.Second, &again); err != nil || !strings.Contains(again.String(), "No shared service ran") {
		t.Fatalf("repeat update = %v\n%s", err, &again)
	}
	kept, err := os.Stat(checkout.installed)
	if _, statErr := os.Stat(filepath.Join(checkout.state, "launches")); err != nil || !os.SameFile(installed, kept) || !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("repeat replaced the binary (%v) or started a service (%v)", err, statErr)
	}
}

// closedReceiver is a confirmation receiver that has gone away.
type closedReceiver struct{}

func (closedReceiver) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

// The caller reads success from the exit status, so a confirmation that
// reached nobody must not end as one.
func TestCheckoutReadinessFailsWhenTheConfirmationReachesNobody(t *testing.T) {
	client := &Client{actor: coordinator, http: &http.Client{Transport: profileTestTransport{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"pid":79,"build_id":"fixture-build-id"}`)
	})}}}
	err := confirmCheckoutReadiness(t.Context(), "", client, nil, 79, checkoutFixtureBuildID, time.Second, nil, closedReceiver{})
	if !errors.Is(err, io.ErrClosedPipe) || !strings.Contains(err.Error(), "pid 79") {
		t.Fatalf("confirmation without a receiver = %v", err)
	}
}
