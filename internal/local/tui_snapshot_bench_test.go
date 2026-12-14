package local

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/pprof"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func BenchmarkTUISnapshotRefresh(b *testing.B) {
	for _, activity := range []string{"idle", "busy"} {
		b.Run(activity, func(b *testing.B) {
			service := benchmarkSnapshotHistory(b, activity == "busy")
			handler := serverFor(service, user).Handler
			for _, windows := range []int{1, 2} {
				for _, flavor := range []string{"legacy", "revision"} {
					b.Run(fmt.Sprintf("%s/%d-window", flavor, windows), func(b *testing.B) {
						benchmarkSnapshotPolling(b, handler, windows, flavor == "revision")
					})
				}
			}
		})
	}
}

func benchmarkSnapshotPolling(b *testing.B, handler http.Handler, windows int, incremental bool) {
	meter := &snapshotMeter{handler: handler}
	clients := make([]*Client, windows)
	views := make([]SnapshotView, windows)
	workers := make([]string, windows)
	for index := range clients {
		clients[index] = &Client{http: &http.Client{Transport: meter}, actor: user}
		workers[index] = fmt.Sprintf("worker_%02d", index)
		if incremental {
			view, _, err := clients[index].RefreshSnapshot(b.Context(), SnapshotView{}, workers[index], nil)
			if err != nil {
				b.Fatal(err)
			}
			if !view.HasConversation(workers[index]) || view.Data.Requests[fmt.Sprintf("request_%02d_00", index)].Reply == "" {
				b.Fatal("the selected conversation was not loaded before timing the unchanged refreshes")
			}
			views[index] = view
		}
	}
	meter.bytes, meter.cpu = 0, 0
	b.ResetTimer()
	cpuStart := snapshotCPU(b)
	for range b.N {
		for index, client := range clients {
			pprof.Do(b.Context(), pprof.Labels("refresh", "client"), func(ctx context.Context) {
				if !incremental {
					if _, err := client.Snapshot(ctx); err != nil {
						b.Fatal(err)
					}
					return
				}
				view, changed, err := client.RefreshSnapshot(ctx, views[index], workers[index], nil)
				if err != nil || changed {
					b.Fatalf("unchanged refresh changed = %t, err = %v", changed, err)
				}
				views[index] = view
			})
		}
	}
	totalCPU := snapshotCPU(b) - cpuStart
	b.StopTimer()
	b.ReportMetric(float64(meter.bytes)/float64(b.N*windows), "B/refresh")
	b.ReportMetric(float64(meter.cpu.Microseconds()), "service-CPU-us")
	b.ReportMetric(float64((totalCPU - meter.cpu).Microseconds()), "clients-CPU-us")
}

func benchmarkSnapshotHistory(b *testing.B, busy bool) *core.Service {
	b.Helper()
	const workers, requests, textBytes = 11, 4, 1_300_000
	home := b.TempDir()
	b.Setenv("HOME", home)
	b.Setenv("CODEX_HOME", home)
	state, repo := b.TempDir(), b.TempDir()
	repo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		b.Fatal(err)
	}
	git := exec.CommandContext(b.Context(), "git", "init", "-q", repo)
	if output, err := git.CombinedOutput(); err != nil {
		b.Fatalf("git init: %v: %s", err, output)
	}
	writeSnapshotHistory(b, state, repo, workers, requests, textBytes)
	binary, err := os.Executable()
	if err != nil {
		b.Fatal(err)
	}
	service := openSnapshotHistory(b, state, binary)
	if !busy {
		return service
	}

	service.SetSilenceThreshold(0)
	service.SetStallLimit(0)
	service.SetSignInCheck(func(context.Context, string, string) error { return nil })
	ids := make([]string, workers)
	for index := range workers {
		receipt, err := service.Submit(core.SubmitInput{WorkerID: fmt.Sprintf("worker_%02d", index), Task: "Start the benchmark turn."}, core.User)
		if err != nil {
			b.Fatal(err)
		}
		ids[index] = receipt.RequestID
	}
	deadline := time.Now().Add(45 * time.Second)
	for _, id := range ids {
		for {
			status, err := service.Status(id)
			if err != nil {
				b.Fatal(err)
			}
			if status.Status == "working" && status.Reply == "benchmark ready" {
				break
			}
			if core.RequestFinished(status.Status) || time.Now().After(deadline) {
				b.Fatalf("benchmark request %s did not reach its held turn: %s (%s), reply %q", id, status.Status, status.Error, status.Reply)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	return service
}

// runSnapshotBenchmarkAppServer answers the read-only Codex startup protocol
// and keeps each test turn open for the duration of the benchmark.
func runSnapshotBenchmarkAppServer() error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	input := bufio.NewScanner(os.Stdin)
	output := json.NewEncoder(os.Stdout)
	for input.Scan() {
		var request struct {
			ID     json.RawMessage
			Method string
		}
		if err := json.Unmarshal(input.Bytes(), &request); err != nil {
			return err
		}
		if request.ID == nil {
			continue
		}
		result := map[string]any{}
		switch request.Method {
		case "thread/start":
			result = map[string]any{"cwd": cwd, "thread": map[string]string{"id": "benchmark"},
				"approvalPolicy": "never", "approvalsReviewer": "user", "sandbox": map[string]string{"type": "readOnly"}}
		case "turn/start":
			result = map[string]any{"turn": map[string]string{"id": "turn"}}
		}
		if err := output.Encode(map[string]any{"id": request.ID, "result": result}); err != nil {
			return err
		}
		if request.Method == "turn/start" {
			if err := output.Encode(map[string]any{"method": "item/agentMessage/delta", "params": map[string]string{
				"threadId": "benchmark", "turnId": "turn", "itemId": "reply", "delta": "benchmark ready",
			}}); err != nil {
				return err
			}
		}
	}
	return input.Err()
}

type snapshotMeter struct {
	handler http.Handler
	bytes   int64
	cpu     time.Duration
}

func (meter *snapshotMeter) RoundTrip(request *http.Request) (*http.Response, error) {
	response := httptest.NewRecorder()
	start := processCPU()
	pprof.Do(request.Context(), pprof.Labels("refresh", "service"), func(ctx context.Context) {
		meter.handler.ServeHTTP(response, request.WithContext(ctx))
	})
	meter.cpu += processCPU() - start
	meter.bytes += int64(response.Body.Len())
	return response.Result(), nil
}

func snapshotCPU(b *testing.B) time.Duration {
	b.Helper()
	cpu := processCPU()
	if cpu < 0 {
		b.Fatal("could not measure process CPU time")
	}
	return cpu
}

func processCPU() time.Duration {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return -1
	}
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
}
