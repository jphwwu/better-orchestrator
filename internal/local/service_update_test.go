package local

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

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
