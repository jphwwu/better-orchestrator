package integration

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

// The runtime may be below a guard. A helper can exit before the next
// sample. Neither the guard nor the helper represents a resident reader.
func TestResidentReaderAccounting(t *testing.T) {
	tree := map[int]idleReaderProcess{
		10: {rssKiB: 500, cpu: 2 * time.Second},
		11: {parent: 10, rssKiB: 200, cpu: time.Second, runtime: true},
		12: {parent: 10, rssKiB: 50, cpu: time.Millisecond},
		13: {parent: 12, rssKiB: 150, cpu: 2 * time.Second, runtime: true},
		14: {parent: 13, rssKiB: 40, cpu: 4 * time.Millisecond},
	}
	got := readerTotals(tree, 10)
	want := readerSample{
		service:  readerUsage{count: 1, rssKiB: 500, cpu: 2 * time.Second},
		runtimes: readerUsage{count: 2, rssKiB: 350, cpu: 3 * time.Second},
		children: readerUsage{count: 2, rssKiB: 90, cpu: 5 * time.Millisecond},
	}
	if got != want {
		t.Fatalf("sample = %+v, want %+v", got, want)
	}
}

type readerUsage struct {
	count  int
	rssKiB int64
	cpu    time.Duration
}

type readerSample struct {
	service, runtimes, children readerUsage
}

func readerTotals(tree map[int]idleReaderProcess, root int) readerSample {
	var sample readerSample
	for pid, process := range tree {
		group := &sample.children
		if pid == root {
			group = &sample.service
		} else if process.runtime {
			group = &sample.runtimes
		}
		group.count++
		group.rssKiB += process.rssKiB
		group.cpu += process.cpu
	}
	return sample
}

func TestResidentReaderRejectsProcessReplacement(t *testing.T) {
	ready := map[int]idleReaderProcess{10: {}, 11: {parent: 10, runtime: true}, 12: {parent: 10}}
	after := map[int]idleReaderProcess{10: {}, 13: {parent: 10, runtime: true}, 12: {parent: 10}}
	if err := checkResidentReaders(ready, after); err == nil {
		t.Fatal("a replacement runtime with the original count was treated as resident")
	}
}

func checkResidentReaders(before, after map[int]idleReaderProcess) error {
	if len(before) != len(after) {
		return fmt.Errorf("process count changed from %d to %d", len(before), len(after))
	}
	for pid, previous := range before {
		process, found := after[pid]
		if !found || previous.parent != process.parent || previous.runtime != process.runtime || previous.cpu > process.cpu {
			return fmt.Errorf("process %d changed identity", pid)
		}
	}
	return nil
}

// BenchmarkResidentReaders keeps each group on the same live service
// from the first prompt until every reader has been closed.
func BenchmarkResidentReaders(b *testing.B) {
	window := readerIdleWindow
	switch os.Getenv("BO_READER_SMOKE") {
	case "1":
		window = time.Second
	case "":
	default:
		b.Fatal("BO_READER_SMOKE must be unset or 1")
	}
	for _, n := range []int{1, 2, 4, 8} {
		b.Run(fmt.Sprintf("%d-readers/idle=%s", n, window), func(b *testing.B) {
			if b.N != 1 {
				b.Fatal("use -benchtime=1x for one observation")
			}
			benchmarkResidentReaders(b, n, window)
			b.ReportMetric(0, "ns/op")
		})
	}
}

func (s readerSample) report(b *testing.B, phase string) {
	for name, group := range map[string]readerUsage{"service": s.service, "runtime": s.runtimes, "other": s.children} {
		prefix := phase + "-" + name
		b.ReportMetric(float64(group.count), prefix+"-processes")
		b.ReportMetric(float64(group.rssKiB), prefix+"-RSS-KiB")
		b.ReportMetric(float64(group.cpu)/float64(time.Millisecond), prefix+"-cumulative-CPU-ms")
	}
	b.ReportMetric(float64(s.service.rssKiB+s.runtimes.rssKiB+s.children.rssKiB), phase+"-total-RSS-KiB")
}

type residentReader struct {
	id, fact string
	sequence int
}

func (r *residentReader) receive(h readerBenchmark, receipt core.Receipt, want string) error {
	got, err := h.client.Wait(h.context, receipt.RequestID, false)
	if err != nil {
		return err
	}
	r.sequence++
	if got.Status != "completed" || got.WorkerID != r.id || got.RequestID != receipt.RequestID ||
		got.Sequence != r.sequence || got.ContextLoss != nil || got.Reply != want {
		return fmt.Errorf("reader %s request %d: unexpected response %+v, want %q", r.id, r.sequence, got, want)
	}
	return nil
}

func (r *residentReader) recall(h readerBenchmark) error {
	receipt, err := h.client.Submit(h.context, core.SubmitInput{WorkerID: r.id, Task: copilottest.RecallSessionFactTask})
	if err != nil {
		return err
	}
	return r.receive(h, receipt, r.fact)
}

func benchmarkResidentReaders(b *testing.B, n int, window time.Duration) {
	h, _ := startReaderBenchmark(b, core.RuntimeCodex, 0, window+10*time.Minute)
	pid := h.service.Process.Pid
	repo, err := filepath.EvalSymlinks(h.repo)
	if err != nil {
		b.Fatal(err)
	}
	const note = "Local uncommitted input.\n"
	path := filepath.Join(repo, "input")
	if err := os.WriteFile(path, []byte(note), 0600); err != nil {
		b.Fatal(err)
	}
	readers := make([]residentReader, n)
	for i := range readers {
		r := &readers[i]
		r.fact = fmt.Sprintf("alder-%d", i)
		input := core.StartInput{Runtime: core.RuntimeCodex, Repository: h.repo, Task: copilottest.RememberSessionFactTask + r.fact}
		if i%2 == 1 {
			input.Runtime, input.Model = core.RuntimeCopilot, "gpt-6.2-sol"
		}
		receipt, err := h.client.Start(h.context, input)
		if err != nil {
			b.Fatal(err)
		}
		r.id = receipt.WorkerID
		if err := r.receive(h, receipt.Receipt, "Saved the fixture detail."); err != nil {
			b.Fatal(err)
		}
	}

	tui, err := local.UserClient()
	if err != nil {
		b.Fatal(err)
	}
	checkReaders := func() {
		b.Helper()
		snapshot, err := tui.Snapshot(h.context)
		if err != nil || len(snapshot.Workers) != n {
			b.Fatalf("expected %d readers, got %d: %v", n, len(snapshot.Workers), err)
		}
		expected := map[string]bool{}
		for _, reader := range readers {
			expected[reader.id] = true
		}
		for _, w := range snapshot.Workers {
			if !expected[w.ID] || w.OwnerID == "" || w.OwnerID != local.CurrentConversationID() || w.Worktree != nil || w.Repository != repo || w.Status != "ready" {
				b.Fatalf("unexpected reader metadata: %+v", w)
			}
			delete(expected, w.ID)
		}
	}
	checkReaders()
	loaded := readerProcessTree(b, h, pid)
	if got := readerTotals(loaded, pid).runtimes.count; got != n {
		b.Fatalf("found %d fake processes, want %d", got, n)
	}
	measureActiveReaders(b, h, readers)
	checkReaders()
	ready := readerProcessTree(b, h, pid)
	if err := checkResidentReaders(loaded, ready); err != nil {
		b.Fatalf("active: %v", err)
	}
	readerTotals(ready, pid).report(b, "ready")
	idle := measureReaderIdleWindow(b, h, "idle", n, ready, window)
	// Check before submitting anything that might take ownership back.
	checkReaders()

	// A single idle window gives each reader one first return. Subsequent
	// samples exercise a warm process, not repeated native session loads.
	var times []time.Duration
	for i := range 30 {
		started := time.Now()
		if err := readers[i%n].recall(h); err != nil {
			b.Fatal(err)
		}
		times = append(times, time.Since(started))
	}
	reportReaderP95(b, "first-return-p95", times[:n])
	reportReaderP95(b, "follow-up-p95", times)
	b.ReportMetric(float64(len(times)), "follow-ups")
	checkReaders()
	awake := readerProcessTree(b, h, pid)
	if err := checkResidentReaders(idle, awake); err != nil {
		b.Fatalf("follow-up: %v", err)
	}
	closeResidentReaders(b, h, readers, awake)
	entries, err := os.ReadDir(repo)
	if err != nil || len(entries) != 2 || entries[0].Name() != ".git" || entries[1].Name() != "input" {
		b.Fatalf("reader checkout changed: %v, %v", entries, err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != note {
		b.Fatalf("reader input changed: %q, %v", data, err)
	}
}

// Sample while the concurrent workload is in flight. Report the full
// sample at peak summed RSS so that all three groups describe one instant.
func measureActiveReaders(b *testing.B, h readerBenchmark, readers []residentReader) {
	done := make(chan error, len(readers))
	for i := range readers {
		go func(r *residentReader) {
			for range 5 {
				if err := r.recall(h); err != nil {
					done <- err
					return
				}
			}
			done <- nil
		}(&readers[i])
	}
	root := h.service.Process.Pid
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	var peak readerSample
	var maximum int64
	samples := 0
	for remaining := len(readers); remaining > 0; {
		select {
		case err := <-done:
			if err != nil {
				b.Fatal(err)
			}
			remaining--
		case <-tick.C:
			tree := readerProcessTree(b, h, root)
			if len(done) == remaining {
				continue
			}
			current := readerTotals(tree, root)
			if current.runtimes.count != len(readers) {
				b.Fatalf("active runtime count = %d, want %d", current.runtimes.count, len(readers))
			}
			samples++
			rss := current.service.rssKiB + current.runtimes.rssKiB + current.children.rssKiB
			if rss > maximum {
				maximum, peak = rss, current
			}
		}
	}
	if samples == 0 {
		b.Fatal("no sample during the active workload")
	}
	b.ReportMetric(float64(samples), "active-samples")
	peak.report(b, "active-peak")
}

func closeResidentReaders(b *testing.B, h readerBenchmark, readers []residentReader, before map[int]idleReaderProcess) {
	root := h.service.Process.Pid
	for _, r := range readers {
		if _, err := h.client.CloseOwnedWorker(h.context, r.id); err != nil {
			b.Fatal(err)
		}
	}
	limit := time.Now().Add(eventDeadline)
	for {
		tree := readerProcessTree(b, h, root)
		// Check the known descendants too, in case a parent exited first.
		survivors := 0
		for pid := range before {
			if pid != root && syscall.Kill(pid, 0) != syscall.ESRCH {
				survivors++
			}
		}
		if len(tree) == 1 && survivors == 0 {
			readerTotals(tree, root).report(b, "closed")
			return
		}
		if time.Now().After(limit) {
			b.Fatalf("after close: %+v, %d earlier descendants remain", readerTotals(tree, root), survivors)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
