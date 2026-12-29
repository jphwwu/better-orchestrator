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

	"github.com/jphwwu/better-orchestrator/internal/local"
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
	type arrival struct {
		index int
		at    time.Time
	}
	entered := make(chan arrival, slow+1)
	var legacy *psService
	for index := range slow {
		service := startPSHandler(t, root, fmt.Sprintf("slow-%02d", index), func(w http.ResponseWriter, r *http.Request) {
			if index == 0 && r.URL.Path == "/ps" {
				http.NotFound(w, r)
				return
			}
			entered <- arrival{index, time.Now()}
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
		entered <- arrival{slow, time.Now()}
		_, _ = io.WriteString(w, `{
			"workers":[{"id":"worker_HEALTHY","name":"healthy","status":"ready","run_label":"Audit",
				"role":"writing","commit":"auto","latest_request_id":"latest","request_ids":["latest"]}],
			"requests":{"latest":{"worker_id":"worker_HEALTHY","status":"failed","commits":0,
				"wip_commit":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}},
			"run_costs":{"Audit":"codex 1 in, 2 out tokens"}
		}`)
	})
	type timedPSResult struct {
		psTestResult
		started time.Time
		elapsed time.Duration
	}
	result := make(chan timedPSResult, 1)
	go func() {
		started := time.Now()
		got := callPSForTest(t.Context(), "--run", "Audit")
		// Record completion before the test goroutine can be scheduled to receive it.
		result <- timedPSResult{got, started, time.Since(started)}
	}()
	arrivals := make([]arrival, 0, slow+1)
	for range psFetchConcurrency {
		arrivals = append(arrivals, awaitPSValue(t, entered))
	}

	got := awaitPSValue(t, result)
	for len(entered) > 0 {
		arrivals = append(arrivals, <-entered)
	}
	// Every first-batch socket stalls. No client slot can free before the
	// deadline of its fetch, including the legacy slot that falls back to /snapshot.
	const firstBatchDeadline = (psFetchBudget - 250*time.Millisecond) / 2
	for _, event := range arrivals {
		elapsed := event.at.Sub(got.started)
		if event.index < psFetchConcurrency {
			t.Logf("first batch: service %d entered at %s", event.index, elapsed)
			continue
		}
		t.Logf("second batch: service %d entered at %s", event.index, elapsed)
		if elapsed < firstBatchDeadline {
			t.Errorf("service %d started at %s while every fetch slot was occupied", event.index, elapsed)
		}
	}
	t.Logf("ps output finished at %s", got.elapsed)
	discovery := time.Now()
	sessions, rejected, err := local.SessionsForReport()
	t.Logf("session discovery (separate sample): %d sockets, %d rejected in %s, error %v",
		len(sessions), rejected, time.Since(discovery), err)
	if got.elapsed > psFetchBudget {
		t.Errorf("ps took %s, budget %s", got.elapsed, psFetchBudget)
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
