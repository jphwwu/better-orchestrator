package local

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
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
	root, state := scriptCheckout(t), shortUpdateState(t)
	installed := filepath.Join(root, "bin", "better-orchestrator")
	goDir := fakeCheckoutBuild(t, installed)
	candidate := filepath.Join(root, "bin", "candidate")
	copyCheckoutFixture(t, installed, candidate)
	t.Setenv("PATH", goDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(stateDirectoryEnv, state)
	gate, stop := filepath.Join(state, "recovered"), filepath.Join(state, "stop")
	t.Setenv("FAKE_READY_FILE", gate)
	t.Setenv("FAKE_STOP_FILE", stop)
	t.Setenv("FAKE_WORKERS", `{"workers":[]}`)
	t.Setenv("FAKE_SERVICE_BUILD_ID", checkoutFixtureBuildID)
	exited := startCheckoutFixture(t, installed, state, "FAKE_SERVICE_BUILD_ID=previous-build")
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
	go func() {
		first <- activateCheckoutBuild(t.Context(), state, candidate, installed, checkoutFixtureBuildID, false, 300*time.Millisecond, &firstOutput, check)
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
	select {
	case err := <-first:
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "readiness unconfirmed") ||
			strings.Contains(firstOutput.String(), "runs the new build") {
			t.Fatalf("before recovery: %v\n%s", err, &firstOutput)
		}
		t.Log(firstOutput.String())
	case <-time.After(10 * time.Second):
		t.Fatal("the first updater did not finish")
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
				err := confirmCheckoutReadiness(t.Context(), client, nil, 79, checkoutFixtureBuildID, time.Second, nil, &output)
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
		err := confirmCheckoutReadiness(t.Context(), client, nil, 79, checkoutFixtureBuildID, time.Second, nil, &output)
		if err != nil || time.Now().Before(recoverAt) || !strings.Contains(output.String(), "new build (pid 79)") {
			t.Fatalf("readiness at %s = %v, output %q", time.Now(), err, &output)
		}
	})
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
