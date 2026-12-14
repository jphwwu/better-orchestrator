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
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func BenchmarkTUISnapshotRefresh(b *testing.B) {
	for _, activity := range []string{"idle", "busy"} {
		b.Run(activity, func(b *testing.B) {
			var active int
			if activity == "busy" {
				active = snapshotBenchmarkWorkers
			}
			service := benchmarkSnapshotHistory(b, active, "Start the benchmark turn.")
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

const (
	snapshotBenchmarkWorkers    = 11
	snapshotBenchmarkStreamTask = "Stream the benchmark tool output."
)

func BenchmarkTUISnapshotStreamingRefresh(b *testing.B) {
	for _, flavor := range []string{"legacy", "revision"} {
		b.Run(flavor, func(b *testing.B) {
			service := benchmarkSnapshotHistory(b, 1, snapshotBenchmarkStreamTask)
			const selected = "worker_00"
			var id string
			for _, worker := range service.Snapshot().Workers {
				if worker.ID == selected {
					id = worker.LatestRequestID
					break
				}
			}
			if id == "" {
				b.Fatal("the streaming worker is missing")
			}
			waitForSnapshotOutput(b, service, id, 0)
			key := core.TUIToolKey{RequestID: id, TurnID: "turn", ItemID: "stream"}
			meter := &snapshotMeter{handler: serverFor(service, user).Handler}
			client := &Client{http: &http.Client{Transport: meter}, actor: user}
			var view SnapshotView
			var lastSize int
			if flavor == "revision" {
				var err error
				view, _, err = client.RefreshSnapshot(b.Context(), view, selected, []core.TUIToolKey{key})
				if err != nil {
					b.Fatal(err)
				}
				lastSize = len(view.outputs[key])
			}
			meter.bytes, meter.cpu = 0, 0
			var totalCPU time.Duration
			b.ResetTimer()
			for range b.N {
				// Wait for the next chunk before timing the real refresh.
				waitForSnapshotOutput(b, service, id, lastSize)
				start := snapshotCPU(b)
				var data core.Snapshot
				pprof.Do(b.Context(), pprof.Labels("refresh", "client"), func(ctx context.Context) {
					if flavor == "legacy" {
						var err error
						data, err = client.Snapshot(ctx)
						if err != nil {
							b.Fatal(err)
						}
						return
					}
					var changed bool
					var err error
					view, changed, err = client.RefreshSnapshot(ctx, view, selected, []core.TUIToolKey{key})
					if err != nil || !changed {
						b.Fatalf("streaming refresh changed = %v, err = %v", changed, err)
					}
					data = view.Data
				})
				totalCPU += snapshotCPU(b) - start
				size := snapshotStreamSize(data.Requests[id])
				if size <= lastSize {
					b.Fatalf("refresh returned %d bytes of output after %d", size, lastSize)
				}
				lastSize = size
			}
			b.StopTimer()
			count := float64(b.N)
			b.ReportMetric(float64(meter.bytes)/count, "B/refresh")
			b.ReportMetric(float64(meter.cpu.Microseconds())/count, "service-CPU-us/refresh")
			b.ReportMetric(float64((totalCPU-meter.cpu).Microseconds())/count, "client-CPU-us/refresh")
		})
	}
}

func waitForSnapshotOutput(b *testing.B, service *core.Service, id string, after int) {
	b.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		status, err := service.Status(id)
		if err != nil {
			b.Fatal(err)
		}
		if snapshotStreamSize(status.Request) > after {
			return
		}
		if core.RequestFinished(status.Status) || time.Now().After(deadline) {
			b.Fatalf("worker stopped sending tool output after %d bytes: %s (%s)", after, status.Status, status.Error)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func snapshotStreamSize(request core.Request) int {
	for _, tool := range request.ToolGroups {
		if tool.ItemID == "stream" {
			return len(tool.Output)
		}
	}
	return 0
}

func benchmarkSnapshotHistory(b *testing.B, active int, task string) *core.Service {
	b.Helper()
	const requests, textBytes = 4, 1_300_000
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
	writeSnapshotHistory(b, state, repo, snapshotBenchmarkWorkers, requests, textBytes)
	binary, err := os.Executable()
	if err != nil {
		b.Fatal(err)
	}
	service := openSnapshotHistory(b, state, binary)
	if active == 0 {
		return service
	}

	service.SetSilenceThreshold(0)
	service.SetStallLimit(0)
	service.SetSignInCheck(func(context.Context, string, string) error { return nil })
	ids := make([]string, active)
	for index := range active {
		receipt, err := service.Submit(core.SubmitInput{WorkerID: fmt.Sprintf("worker_%02d", index), Task: task}, core.User)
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
			Params struct{ Input []struct{ Text string } }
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
			if len(request.Params.Input) == 1 && strings.HasSuffix(request.Params.Input[0].Text, snapshotBenchmarkStreamTask) {
				return streamSnapshotBenchmarkOutput(output)
			}
		}
	}
	return input.Err()
}

func streamSnapshotBenchmarkOutput(output *json.Encoder) error {
	if err := output.Encode(map[string]any{"method": "item/started", "params": map[string]any{
		"threadId": "benchmark", "turnId": "turn",
		"item": map[string]string{"id": "stream", "type": "commandExecution", "command": "benchmark output"},
	}}); err != nil {
		return err
	}
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	chunk := strings.Repeat("x", 255) + "\n"
	for range ticker.C {
		if err := output.Encode(map[string]any{"method": "item/commandExecution/outputDelta", "params": map[string]string{
			"threadId": "benchmark", "turnId": "turn", "itemId": "stream", "delta": chunk,
		}}); err != nil {
			return err
		}
	}
	return nil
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
