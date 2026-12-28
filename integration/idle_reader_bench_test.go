package integration

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

const readerIdleWindow = 5 * time.Minute

// BenchmarkIdleReaders compares the resident baseline with the quiescent
// history after an orderly service restart. The restart is a synthetic
// comparison and does not model an implemented idle release policy.
func BenchmarkIdleReaders(b *testing.B) {
	forReaderBenchmarks(b, func(b *testing.B, runtime core.Runtime, readers int) {
		if b.N != 1 {
			b.Fatal("use -benchtime=1x for a single five-minute observation per phase")
		}
		h, _ := startReaderBenchmark(b, runtime, readers, 2*readerIdleWindow+harnessLifetime)
		resident := measureReaderIdle(b, h, "resident", readers)
		restartReaderBenchmark(b, h)
		for pid := range resident {
			if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
				b.Fatalf("previous service or runtime process %d may still exist: %v", pid, err)
			}
		}
		measureReaderIdle(b, h, "after-service-restart", 0)
		b.ReportMetric(0, "ns/op")
	})
}

// BenchmarkReaderFollowUp pairs resident and after-restart requests on the
// same worker. Use -benchtime=30x to collect 30 pairs per case. Configure all
// runtimes as fakes before starting the service.
func BenchmarkReaderFollowUp(b *testing.B) {
	forReaderBenchmarks(b, func(b *testing.B, runtime core.Runtime, readers int) {
		h, workers := startReaderBenchmark(b, runtime, readers, 10*time.Minute)
		var resident, recovered, extra, restart []time.Duration
		for b.Loop() {
			reader := len(resident) % len(workers)
			warm := timedReaderFollowUp(b, h, workers[reader])
			restart = append(restart, restartReaderBenchmark(b, h))
			cold := timedReaderFollowUp(b, h, workers[reader])
			resident = append(resident, warm)
			recovered = append(recovered, cold)
			extra = append(extra, cold-warm)
			for index, workerID := range workers {
				if index != reader {
					timedReaderFollowUp(b, h, workerID)
				}
			}
		}
		reportReaderP95(b, "resident-follow-up-p95", resident)
		reportReaderP95(b, "after-restart-follow-up-p95", recovered)
		reportReaderP95(b, "paired-follow-up-overhead-p95", extra)
		reportReaderP95(b, "service-restart-p95", restart)
		b.ReportMetric(float64(len(resident)), "pairs")
		b.ReportMetric(0, "ns/op")
	})
}

func forReaderBenchmarks(b *testing.B, run func(*testing.B, core.Runtime, int)) {
	b.Helper()
	for _, runtime := range []core.Runtime{core.RuntimeCodex, core.RuntimeCopilot} {
		for _, readers := range []int{1, 2, 4, 8} {
			b.Run(fmt.Sprintf("%s/%d-readers", runtime, readers), func(b *testing.B) {
				run(b, runtime, readers)
			})
		}
	}
}

type readerBenchmark struct {
	*harness
	client *local.Client
}

func startReaderBenchmark(b *testing.B, runtime core.Runtime, readers int, lifetime time.Duration) (readerBenchmark, []string) {
	b.Helper()
	executable, err := os.Executable()
	if err != nil {
		b.Fatal(err)
	}
	b.Setenv("BETTER_ORCHESTRATOR_TEST_CODEX", executable)
	b.Setenv("BETTER_ORCHESTRATOR_TEST_SESSION_FIXTURE", "1")
	copilottest.Install(b, executable)
	h := prepareHarness(b, http.NotFoundHandler(), suiteBinary, lifetime)
	h.startServiceFor(b)

	b.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", h.stateDir)
	b.Setenv("CLAUDE_CODE_SESSION_ID", "idle-reader-benchmark")
	client, err := local.CoordinatorClient()
	if err != nil {
		b.Fatal(err)
	}
	bench := readerBenchmark{harness: h, client: client}

	workers := make([]string, 0, readers)
	for range readers {
		input := core.StartInput{Runtime: runtime, Repository: h.repo, Task: independent}
		if runtime == core.RuntimeCopilot {
			input.Model = "gpt-6.2-sol"
		}
		receipt, err := client.Start(h.context, input)
		if err != nil {
			b.Fatal(err)
		}
		bench.wait(b, receipt.Receipt)
		workers = append(workers, receipt.WorkerID)
	}
	return bench, workers
}

func (h readerBenchmark) wait(b *testing.B, receipt core.Receipt) {
	b.Helper()
	result, err := h.client.Wait(h.context, receipt.RequestID, false)
	if err != nil || result.Status != "completed" || result.WorkerID != receipt.WorkerID {
		b.Fatalf("request %s = %s (%s), %v", receipt.RequestID, result.Status, result.Error, err)
	}
}

func timedReaderFollowUp(b *testing.B, h readerBenchmark, workerID string) time.Duration {
	b.Helper()
	started := time.Now()
	receipt, err := h.client.Submit(h.context, core.SubmitInput{WorkerID: workerID, Task: independent})
	if err != nil {
		b.Fatal(err)
	}
	h.wait(b, receipt)
	return time.Since(started)
}

func restartReaderBenchmark(b *testing.B, h readerBenchmark) time.Duration {
	b.Helper()
	started := time.Now()
	if err := h.service.Process.Signal(os.Interrupt); err != nil {
		b.Fatal(err)
	}
	if err := h.service.Wait(); err != nil {
		b.Fatalf("stop benchmark service: %v", err)
	}
	h.startServiceFor(b)
	return time.Since(started)
}

func reportReaderP95(b *testing.B, name string, samples []time.Duration) {
	slices.Sort(samples)
	rank := (95*len(samples) + 99) / 100
	b.ReportMetric(float64(samples[rank-1])/float64(time.Millisecond), name+"-ms")
}

type idleReaderProcess struct {
	parent  int
	runtime bool
	rssKiB  int64
	cpu     time.Duration
}

func measureReaderIdle(b *testing.B, h readerBenchmark, phase string, readers int) map[int]idleReaderProcess {
	b.Helper()
	servicePID := h.service.Process.Pid
	before := readerProcessTree(b, h, servicePID)
	return measureReaderIdleWindow(b, h, phase, readers, before, readerIdleWindow)
}

func measureReaderIdleWindow(b *testing.B, h readerBenchmark, phase string, readers int, before map[int]idleReaderProcess, window time.Duration) map[int]idleReaderProcess {
	b.Helper()
	servicePID := h.service.Process.Pid
	started := time.Now()
	sampleAt := func(offset time.Duration) map[int]idleReaderProcess {
		b.Helper()
		select {
		case <-time.After(time.Until(started.Add(offset))):
		case <-h.context.Done():
			b.Fatal(h.context.Err())
		}
		return readerProcessTree(b, h, servicePID)
	}
	middle := sampleAt(window / 2)
	if err := checkResidentReaders(before, middle); err != nil {
		b.Fatalf("%s midpoint: %v", phase, err)
	}
	readerTotals(middle, servicePID).report(b, phase+"-midpoint")
	after := sampleAt(window)
	elapsed := time.Since(started)
	if err := checkResidentReaders(middle, after); err != nil {
		b.Fatalf("%s: %v", phase, err)
	}
	initial, current := readerTotals(before, servicePID), readerTotals(after, servicePID)
	if (readers == 0 && len(after) != 1) || current.runtimes.count != readers {
		b.Fatalf("%s tree = %+v, want %d runtime processes and no descendants after restart", phase, current, readers)
	}
	current.report(b, phase)
	b.ReportMetric(elapsed.Seconds(), phase+"-seconds")
	b.ReportMetric(100*float64(current.service.cpu-initial.service.cpu)/float64(elapsed), phase+"-service-CPU-%")
	b.ReportMetric(100*float64(current.runtimes.cpu-initial.runtimes.cpu)/float64(elapsed), phase+"-runtime-CPU-%")
	b.ReportMetric(100*float64(current.children.cpu-initial.children.cpu)/float64(elapsed), phase+"-other-CPU-%")
	return after
}

// readerProcessTree scopes the sample to the private service and its
// descendants, including runtime guards. CPU covers processes present at
// both ends of the window. Short-lived processes between samples are absent.
func readerProcessTree(b *testing.B, h readerBenchmark, root int) map[int]idleReaderProcess {
	b.Helper()
	executable, err := os.Executable()
	if err != nil {
		b.Fatal(err)
	}
	// Both fixture launchers exec the test binary. Read comm in the same
	// snapshot as RSS so a transient helper cannot vanish between queries.
	fake := filepath.Base(executable)
	if runtime.GOOS == "linux" && len(fake) > 15 {
		fake = fake[:15]
	}
	cmd := exec.CommandContext(h.context, "/bin/ps", "-A", "-ww", "-o", "pid=", "-o", "ppid=", "-o", "rss=", "-o", "time=", "-o", "comm=")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		b.Fatal(err)
	}
	processes := make(map[int]idleReaderProcess)
	children := make(map[int][]int)
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			b.Fatal("missing process counters in ps output")
		}
		pid, pidErr := strconv.Atoi(fields[0])
		parent, parentErr := strconv.Atoi(fields[1])
		rss, rssErr := strconv.ParseInt(fields[2], 10, 64)
		cpu, cpuErr := parseReaderCPUTime(fields[3])
		if pidErr != nil || parentErr != nil || rssErr != nil || cpuErr != nil {
			b.Fatalf("unreadable process counters: %q", fields[:4])
		}
		isFake := filepath.Base(strings.Join(fields[4:], " ")) == fake
		processes[pid] = idleReaderProcess{parent: parent, runtime: isFake, rssKiB: rss, cpu: cpu}
		children[parent] = append(children[parent], pid)
	}
	if _, found := processes[root]; !found {
		b.Fatalf("benchmark service PID %d is missing", root)
	}
	tree := make(map[int]idleReaderProcess)
	queue := []int{root}
	for len(queue) != 0 {
		pid := queue[0]
		queue = queue[1:]
		tree[pid] = processes[pid]
		queue = append(queue, children[pid]...)
	}
	return tree
}

// ps uses MM:SS.ss on macOS and [DD-]HH:MM:SS on Linux.
func parseReaderCPUTime(value string) (time.Duration, error) {
	var days time.Duration
	if day, remainder, found := strings.Cut(value, "-"); found {
		count, err := strconv.Atoi(day)
		if err != nil {
			return 0, err
		}
		days = time.Duration(count) * 24 * time.Hour
		value = remainder
	}
	var seconds float64
	for field := range strings.SplitSeq(value, ":") {
		part, err := strconv.ParseFloat(field, 64)
		if err != nil {
			return 0, err
		}
		seconds = seconds*60 + part
	}
	return days + time.Duration(seconds*float64(time.Second)), nil
}
