package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestUpdatePollsAllWorkersUntilIdle(t *testing.T) {
	synctest.Test(t, testUpdatePollsAllWorkersUntilIdle)
}

func testUpdatePollsAllWorkersUntilIdle(t *testing.T) {
	var ready atomic.Bool
	polled := make(chan struct{}, 1)
	client := &Client{actor: coordinator, http: &http.Client{Transport: profileTestTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/workers" || r.URL.Query().Get("all") != "true" {
			http.NotFound(w, r)
			return
		}
		status := "awaiting approval"
		if ready.Load() {
			status = "ready"
		}
		_ = json.NewEncoder(w).Encode(core.WorkerList{Workers: []core.Worker{
			{ID: "busy-worker", Status: status},
			{ID: "finished-worker", Status: "failed"},
		}})
		select {
		case polled <- struct{}{}:
		default:
		}
	})}}}
	const pid = 123
	servicePID := func(context.Context) (int, error) { return pid, nil }
	deadline := time.Now().Add(time.Minute)
	_, err := waitForIdleService(t.Context(), client, servicePID, false, deadline)
	if !errors.Is(err, ErrUpdateBusy) || !strings.Contains(err.Error(), "busy-worker: awaiting approval") ||
		strings.Contains(err.Error(), "finished-worker") {
		t.Fatalf("update refusal = %v, want the busy worker", err)
	}
	<-polled

	type answer struct {
		pid int
		err error
	}
	done := make(chan answer, 1)
	go func() {
		pid, err := waitForIdleService(t.Context(), client, servicePID, true, deadline)
		done <- answer{pid, err}
	}()
	select {
	case <-polled:
	case result := <-done:
		t.Fatalf("update ended before the worker became idle: %+v", result)
	case <-time.After(5 * time.Second):
		t.Fatal("update did not check workers")
	}
	ready.Store(true)
	waitStarted := time.Now()
	select {
	case result := <-done:
		if result.err != nil || result.pid != pid {
			t.Fatalf("idle service = %+v, want pid %d", result, pid)
		}
		if elapsed := time.Since(waitStarted); elapsed != 10*time.Second {
			t.Errorf("busy worker was polled after %s, want 10s", elapsed)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("update did not resume after the worker became idle")
	}
}

func TestUpdateCountsWorkerInCorrectionLoopAsBusy(t *testing.T) {
	client := &Client{actor: coordinator, http: &http.Client{Transport: profileTestTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(core.WorkerList{Workers: []core.Worker{
			{ID: "held-writer", Status: "ready", InCorrectionLoop: true},
			{ID: "idle-worker", Status: "ready"},
		}})
	})}}}
	servicePID := func(context.Context) (int, error) { return 123, nil }

	_, err := waitForIdleService(t.Context(), client, servicePID, false, time.Now().Add(time.Minute))
	if !errors.Is(err, ErrUpdateBusy) || !strings.Contains(err.Error(), "held-writer: ready, in an active correction loop") ||
		strings.Contains(err.Error(), "idle-worker") {
		t.Fatalf("update refusal = %v, want the writer in a correction loop", err)
	}
}

func TestGoUpdateReadinessWaitsPastTenSeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const pid = 123
		start := time.Now()
		exited := make(chan error)
		identity, err := confirmGoServiceReadiness(t.Context(), "", updateReadinessLimit, pid, func(ctx context.Context) (ServiceIdentity, error) {
			if time.Since(start) < 11*time.Second {
				<-ctx.Done()
				return ServiceIdentity{}, ctx.Err()
			}
			return ServiceIdentity{PID: pid}, nil
		}, exited)
		if err != nil || identity.PID != pid || time.Since(start) < 11*time.Second {
			t.Fatalf("readiness after %s = %+v, %v", time.Since(start), identity, err)
		}
	})
}

func TestGoUpdateResumesPendingReadiness(t *testing.T) {
	testGoUpdateResumesPendingReadiness(t, false)
}

func TestGoUpdateConfirmsPendingServiceButDefersSkillForBusyWorkers(t *testing.T) {
	testGoUpdateResumesPendingReadiness(t, true)
}

func testGoUpdateResumesPendingReadiness(t *testing.T, busy bool) {
	t.Helper()
	dir := shortUpdateState(t)
	executable := filepath.Join(dir, "installed")
	candidate := filepath.Join(dir, "candidate")
	writeUpdateFixture(t, executable, "old")
	// The installed fixture must answer the post-confirmation skill check.
	writeUpdateFixture(t, candidate, "#!/bin/sh\n[ \"$*\" = \"update --sync-skill\" ] && echo skill-checked\n")
	build := buildinfo.Build{Version: "v2"}
	_, err := activateInstalledBuild(dir, candidate, goServiceUpdate{Executable: executable, Build: build}, func() (ServiceIdentity, error) {
		return ServiceIdentity{}, context.DeadlineExceeded
	}, func() error {
		t.Fatal("an unanswered readiness probe triggered rollback")
		return nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("initial update = %v", err)
	}

	if err := writeServicePID(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ServiceExecutablePath(dir), []byte(executable), 0600); err != nil {
		t.Fatal(err)
	}
	listener, err := listen(dir, coordinator)
	if err != nil {
		t.Fatal(err)
	}
	received, ready := make(chan struct{}, 1), make(chan struct{})
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/workers" && r.URL.Query().Get("all") == "true" {
			var workers core.WorkerList
			if busy {
				workers.Workers = []core.Worker{{ID: "new-worker", Status: "working"}}
			}
			writeJSON(w, http.StatusOK, workers)
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/service" {
			t.Errorf("unexpected readiness action %s %s", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		select {
		case received <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-ready:
			writeJSON(w, http.StatusOK, ServiceIdentity{PID: os.Getpid(), Build: build})
		}
	})}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()
	defer listener.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- updateGoInstallation(ctx, dir, executable, false, updateReadinessLimit, io.Discard, nil)
	}()
	select {
	case <-received:
	case err := <-done:
		t.Fatalf("pending update did not probe the service: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("pending update did not probe the service")
	}
	if err := updateGoInstallation(t.Context(), dir, executable, false, time.Second, io.Discard, nil); err == nil ||
		!strings.Contains(err.Error(), "another update is already running") {
		t.Fatalf("concurrent update = %v", err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled update = %v", err)
	}
	close(ready)
	var output strings.Builder
	err = updateGoInstallation(t.Context(), dir, executable, false, 10*time.Second, &output, nil)
	if !strings.Contains(output.String(), fmt.Sprintf("pid %d", os.Getpid())) {
		t.Fatalf("repeat update = %v, output %q", err, output.String())
	}
	if busy {
		if !errors.Is(err, ErrUpdateBusy) || !strings.Contains(err.Error(), "new-worker") || strings.Contains(output.String(), "skill-checked") {
			t.Fatalf("busy repeat = %v, output %q", err, output.String())
		}
	} else if err != nil || !strings.Contains(output.String(), "skill-checked") {
		t.Fatalf("idle repeat = %v, output %q", err, output.String())
	}
	if data, err := os.ReadFile(executable + ".previous"); err != nil || string(data) != "old" {
		t.Fatalf("backup after repeat update = %q, %v", data, err)
	}
	if _, err := os.Stat(goServiceUpdatePath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("completed update record = %v, want it cleared", err)
	}
}
