package local

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// BenchmarkPS runs the actual CLI against eight independent core services on
// private Unix sockets. The fixture has 16 workers, 48 requests and 115.2 MB
// of reply and tool output. Each command runs as a new process. Three untimed
// calls warm the services and filesystem before recording latency.
//
// Build one binary at the pre-change revision and one at the candidate
// revision. Run each mode in a separate test process to reset peak RSS:
//
//	BETTER_ORCHESTRATOR_PS_BASELINE=/absolute/path/to/old/better-orchestrator go test ./internal/local -run '^$' -bench '^BenchmarkPS$/^baseline$' -benchtime=60x -count=1
//	BETTER_ORCHESTRATOR_PS_CANDIDATE=/absolute/path/to/new/better-orchestrator go test ./internal/local -run '^$' -bench '^BenchmarkPS$/^summary$' -benchtime=60x -count=1
//
// Run builds and benchmarks through the host's heavy-step queue. Record OS,
// CPU and Go version. Compare p95, response body bytes, CPU per call and
// peak RSS. The summary target is p95 below 250 ms over the 60 samples.
// The services share the benchmark process, so service peak RSS
// includes the harness and history load. Client peak RSS is the largest
// peak among the measured CLI processes.
func BenchmarkPS(b *testing.B) {
	for _, mode := range []struct{ name, binaryEnv, path string }{
		{"baseline", "BETTER_ORCHESTRATOR_PS_BASELINE", "/snapshot"},
		{"summary", "BETTER_ORCHESTRATOR_PS_CANDIDATE", workerOverviewPath},
	} {
		b.Run(mode.name, func(b *testing.B) {
			benchmarkPSCalls(b, mode.binaryEnv, mode.path)
		})
	}
}

func benchmarkPSCalls(b *testing.B, binaryEnv, path string) {
	binary := os.Getenv(binaryEnv)
	if !filepath.IsAbs(binary) {
		b.Fatalf("set %s to the absolute path of the CLI binary for this mode", binaryEnv)
	}
	const services, workers, requests, textBytes = 8, 2, 3, 1_200_000
	b.Setenv("HOME", b.TempDir())
	b.Setenv("BETTER_ORCHESTRATOR_REPO", "")
	b.Setenv(alertsOffEnv, "1")
	root, err := os.MkdirTemp("", "psb")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = os.RemoveAll(root) })
	b.Setenv(stateDirectoryEnv, root)
	var bodyBytes, reads, unexpected atomic.Int64
	for index := range services {
		dir := root
		if index > 0 {
			dir = filepath.Join(root, sessionsDirectory, fmt.Sprintf("s%d", index))
			if err := os.MkdirAll(dir, 0700); err != nil {
				b.Fatal(err)
			}
		}
		writeSnapshotHistory(b, dir, dir, workers, requests, textBytes)
		service := openSnapshotHistory(b, dir, "")
		label := "Benchmark audit"
		for worker := range workers {
			if _, err := service.RenameWorker(core.RenameInput{WorkerID: fmt.Sprintf("worker_%02d", worker), RunLabel: &label}); err != nil {
				b.Fatal(err)
			}
		}
		listener, err := listen(dir, user)
		if err != nil {
			b.Fatal(err)
		}
		server := serverFor(service, user)
		handler := server.Handler
		server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reads.Add(1)
			if r.Method != http.MethodGet || r.URL.Path != path {
				unexpected.Add(1)
			}
			handler.ServeHTTP(psByteMeter{ResponseWriter: w, total: &bodyBytes}, r)
		})
		b.Cleanup(func() { _ = server.Close() })
		go server.Serve(listener)
	}

	run := func() (time.Duration, *syscall.Rusage) {
		b.Helper()
		cmd := exec.CommandContext(b.Context(), binary, "ps")
		start := time.Now()
		output, err := cmd.CombinedOutput()
		elapsed := time.Since(start)
		if err != nil || bytes.Count(output, []byte("\n")) != 1+services*(workers+1) ||
			bytes.Count(output, []byte("run Benchmark audit:")) != services {
			b.Fatalf("ps: %v\n%s", err, output)
		}
		return elapsed, cmd.ProcessState.SysUsage().(*syscall.Rusage)
	}
	for range 3 {
		run()
	}
	reads.Store(0)
	unexpected.Store(0)
	bodyBytes.Store(0)
	durations := make([]time.Duration, b.N)
	var cpu time.Duration
	var peakRSS int64
	b.ResetTimer()
	serviceCPU := snapshotCPU(b)
	for index := range durations {
		elapsed, usage := run()
		durations[index] = elapsed
		cpu += time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
		peakRSS = max(peakRSS, int64(usage.Maxrss))
	}
	serviceCPU = snapshotCPU(b) - serviceCPU
	b.StopTimer()
	if unexpected.Load() != 0 || reads.Load() != int64(services*b.N) {
		b.Fatalf("%s mode received %d calls (%d using a different route), want %d", path, reads.Load(), unexpected.Load(), services*b.N)
	}
	if path == "/snapshot" && bodyBytes.Load() < 114_000_000*int64(b.N) {
		b.Fatal("the legacy responses did not contain the benchmark history")
	}
	if path == workerOverviewPath && bodyBytes.Load() >= 114_000*int64(b.N) {
		b.Fatal("the summary responses exceeded 114 KB per call for this fixture")
	}
	var serviceUsage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &serviceUsage); err != nil {
		b.Fatal(err)
	}
	slices.Sort(durations)
	count := float64(b.N)
	b.ReportMetric(float64(durations[(95*b.N+99)/100-1])/float64(time.Millisecond), "p95-ms")
	b.ReportMetric(float64(bodyBytes.Load())/count, "body-B/op")
	b.ReportMetric(float64(cpu.Microseconds())/count, "client-CPU-us/op")
	b.ReportMetric(float64(serviceCPU.Microseconds())/count, "service-CPU-us/op")
	b.ReportMetric(psRSSMiB(peakRSS), "client-peak-RSS-MiB")
	b.ReportMetric(psRSSMiB(int64(serviceUsage.Maxrss)), "service-peak-RSS-MiB")
}

type psByteMeter struct {
	http.ResponseWriter
	total *atomic.Int64
}

func (w psByteMeter) Write(body []byte) (int, error) {
	w.total.Add(int64(len(body)))
	n, err := w.ResponseWriter.Write(body)
	if n != len(body) {
		w.total.Add(int64(n - len(body)))
	}
	return n, err
}

func psRSSMiB(maxRSS int64) float64 {
	if runtime.GOOS != "darwin" {
		maxRSS *= 1024
	}
	return float64(maxRSS) / (1024 * 1024)
}
