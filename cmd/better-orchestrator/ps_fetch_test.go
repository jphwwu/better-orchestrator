package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type psTestResult struct {
	output string
	err    error
}

func callPSForTest(ctx context.Context, args ...string) psTestResult {
	var out bytes.Buffer
	err := runPS(ctx, args, &out, psClock)
	return psTestResult{output: out.String(), err: err}
}

func awaitPSValue[T any](t *testing.T, values <-chan T) T {
	t.Helper()
	select {
	case value := <-values:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the ps fixture")
		var zero T
		return zero
	}
}

func TestPSLimitsFetchesAndKeepsHealthyResultsAfterSeveralSlowServices(t *testing.T) {
	root := psStateDirectory(t)
	const slow = psFetchConcurrency + 1
	entered := make(chan struct{}, slow)
	var legacy *psService
	for index := range slow {
		service := startPSHandler(t, root, fmt.Sprintf("slow-%02d", index), func(w http.ResponseWriter, r *http.Request) {
			if index == 0 && r.URL.Path == "/ps" {
				http.NotFound(w, r)
				return
			}
			entered <- struct{}{}
			<-r.Context().Done()
		})
		if index == 0 {
			legacy = service
		}
	}
	healthy := startPSHandler(t, root, "z-healthy", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/ps" || r.URL.Query().Get("run") != "Audit" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{
			"workers":[{"id":"worker_HEALTHY","name":"healthy","status":"ready","run_label":"Audit",
				"role":"writing","commit":"auto","latest_request_id":"latest","request_ids":["latest"]}],
			"requests":{"latest":{"worker_id":"worker_HEALTHY","status":"failed","commits":0,
				"wip_commit":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}},
			"run_costs":{"Audit":"codex 1 in, 2 out tokens"}
		}`)
	})
	result := make(chan psTestResult, 1)
	started := time.Now()
	go func() { result <- callPSForTest(t.Context(), "--run", "Audit") }()
	for range psFetchConcurrency {
		awaitPSValue(t, entered)
	}
	select {
	case <-entered:
		t.Fatal("more than one batch of fetches started while every slot was occupied")
	case <-time.After(100 * time.Millisecond):
	}

	got := awaitPSValue(t, result)
	if elapsed := time.Since(started); elapsed > psFetchBudget {
		t.Errorf("ps took %s, budget %s", elapsed, psFetchBudget)
	}
	want := fmt.Sprintf("(%d unavailable, 1 received: timed out)", slow)
	if got.err == nil || !strings.Contains(got.err.Error(), want) || strings.Contains(got.err.Error(), root) ||
		strings.Contains(got.err.Error(), "slow-") || strings.Contains(got.err.Error(), "z-healthy") {
		t.Errorf("ps diagnostic = %v, want %s without socket or session names", got.err, want)
	}
	if !strings.Contains(got.output, "healthy") || !strings.Contains(got.output, "✕ failed · WIP saved") ||
		!strings.Contains(got.output, "run Audit: codex 1 in, 2 out tokens (partial report)") {
		t.Errorf("partial ps output = %q", got.output)
	}
	if sent := healthy.sent(); !slices.Equal(sent, []string{"GET /ps"}) {
		t.Errorf("healthy service received %v, want only the overview", sent)
	}
	if sent := legacy.sent(); !slices.Equal(sent, []string{"GET /ps", "GET /snapshot"}) {
		t.Errorf("slow older service received %v, want one overview probe and legacy snapshot", sent)
	}
}

func TestPSDiscardsLateResponseBeforeTwoParallelReports(t *testing.T) {
	root := psStateDirectory(t)
	first, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	fresh := make(chan struct{}, 2)
	oldWrite := make(chan struct{})
	var calls atomic.Int32
	startPSHandler(t, root, "late", func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(first)
			select {
			case <-fresh:
			case <-release:
				return
			}
			_, _ = io.WriteString(w, `{"workers":[{"id":"worker_STALE","name":"stale","status":"ready"}]}`)
			close(oldWrite)
			return
		}
		fresh <- struct{}{}
		select {
		case <-oldWrite:
		case <-release:
			return
		}
		_, _ = io.WriteString(w, `{"workers":[{"id":"worker_CURRENT","name":"current","status":"ready"}]}`)
	})

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	expired := make(chan psTestResult, 1)
	go func() { expired <- callPSForTest(ctx) }()
	awaitPSValue(t, first)
	if got := awaitPSValue(t, expired); got.err == nil || !strings.Contains(got.err.Error(), "timed out") || got.output != "" {
		t.Fatalf("expired ps = %+v", got)
	}

	current := make(chan psTestResult, 2)
	for range 2 {
		go func() { current <- callPSForTest(t.Context()) }()
	}
	for range 2 {
		if got := awaitPSValue(t, current); got.err != nil || !strings.Contains(got.output, "current") || strings.Contains(got.output, "stale") {
			t.Errorf("parallel ps = %+v", got)
		}
	}
	if calls.Load() != 3 {
		t.Errorf("received %d requests, want one for each of the three calls", calls.Load())
	}
}
