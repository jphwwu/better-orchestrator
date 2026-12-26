package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/runtimeowner"
)

// A restarted service recovers each writer in a background run of its own: it
// ends what the attempt records of that writer name, removes the records, and
// then settles the Git broker's state in that writer's Git directory. What
// another worker completes says nothing about that run.
//
// The run ends in one of two states. Recovered: the crashed service's attempts
// have ended, the unfinished Git broker setup is cleared, and status confirms
// that this writer has no hold. Held:
// the service logs why the writer's worktree stays held. Neither within the
// deadline fails the test.

// writerRecovery is what shows the recovery of one writer.
type writerRecovery struct {
	request        testReceipt
	records, state string
	// left are the records the crashed service left. A later request of the
	// writer makes its own, which are no part of this recovery.
	left []string
}

// watchRecovery leaves an unfinished Git broker setup for the writer, as a
// service that ended during one does. Call it while no service runs.
func (f *writerFixture) watchRecovery(request testReceipt, tree workerCheckout) writerRecovery {
	f.t.Helper()
	recovery := writerRecovery{
		request: request,
		records: runtimeowner.Directory(f.h.stateDir, request.WorkerID),
		state:   filepath.Join(tree.GitDir, "better-orchestrator-git"),
	}
	if err := os.MkdirAll(recovery.state, 0o700); err != nil {
		f.t.Fatal(err)
	}
	for _, name := range []string{"owner", "process.json.tmp"} {
		if err := os.WriteFile(filepath.Join(recovery.state, name), nil, 0o600); err != nil {
			f.t.Fatal(err)
		}
	}
	left, err := runtimeowner.Pending(recovery.records)
	if err != nil {
		f.t.Fatal(err)
	}
	recovery.left = left
	return recovery
}

// delayRecovery takes the Git broker's lock of the watched writer, so that its
// recovery cannot finish before release. The service waits for the lock only
// for a bounded time and then holds the writer.
func (f *writerFixture) delayRecovery(recovery writerRecovery) (release func()) {
	f.t.Helper()
	state, err := os.Open(recovery.state)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := syscall.Flock(int(state.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.t.Fatal(errors.Join(err, state.Close()))
	}
	release = sync.OnceFunc(func() {
		_ = syscall.Flock(int(state.Fd()), syscall.LOCK_UN)
		_ = state.Close()
	})
	f.t.Cleanup(release)
	return release
}

// recoveryFiles reports unfinished recovery artifacts. The service can keep
// ended attempt records until delivery allows private directory collection.
func (r writerRecovery) recoveryFiles() string {
	var pending []string
	ids, err := runtimeowner.Pending(r.records)
	if err != nil {
		pending = append(pending, err.Error())
	}
	for _, id := range ids {
		if !slices.Contains(r.left, id) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(r.records, id+".json"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		var record runtimeowner.Record
		if err != nil || json.Unmarshal(data, &record) != nil || record.Attempt != id || !record.Ended {
			pending = append(pending, "unsettled attempt "+id)
		}
	}
	for _, name := range []string{"process.json", "index.lock", "index", "owner", "process.json.tmp"} {
		if _, err := os.Lstat(filepath.Join(r.state, name)); !errors.Is(err, os.ErrNotExist) {
			pending = append(pending, fmt.Sprintf("Git broker file %s: %v", name, err))
		}
	}
	return strings.Join(pending, ", ")
}

func TestWriterRecoveryChecksFinalBrokerCleanup(t *testing.T) {
	dir := t.TempDir()
	recovery := writerRecovery{records: filepath.Join(dir, "attempts"), state: dir}
	// Clearing the owner's marker can succeed before removing this path fails.
	last := filepath.Join(dir, "process.json.tmp")
	if err := os.Mkdir(last, 0o700); err != nil {
		t.Fatal(err)
	}
	member := filepath.Join(last, "still-present")
	writeTestFile(t, member, "unfinished cleanup")
	if left := recovery.recoveryFiles(); !strings.Contains(left, "process.json.tmp") {
		t.Fatalf("unfinished final cleanup was missed: %q", left)
	}
	if err := os.Remove(member); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(last); err != nil {
		t.Fatal(err)
	}
	if left := recovery.recoveryFiles(); left != "" {
		t.Fatalf("cleanup complete, remaining artifacts: %s", left)
	}
}

// holdReason is the service's logged reason for holding the writer's worktree,
// or empty when it logged none.
func (f *writerFixture) holdReason(workerID string) string {
	f.t.Helper()
	log := readFile(f.t, filepath.Join(f.h.stateDir, "service.log"))
	var reason string
	for line := range strings.SplitSeq(log, "\n") {
		if strings.Contains(line, "worker "+workerID+": something of the worker's earlier request may still change its worktree") {
			reason = line
		}
	}
	return reason
}

// requireRecovered waits until each writer's own recovery is complete. A held
// writer fails at once with the service's reason.
func (f *writerFixture) requireRecovered(recoveries ...writerRecovery) {
	f.t.Helper()
	for _, recovery := range recoveries {
		f.awaitRecovery(recovery, false)
	}
}

// requireHeld waits until the service reports that it holds the writer.
func (f *writerFixture) requireHeld(recovery writerRecovery) string {
	f.t.Helper()
	return f.awaitRecovery(recovery, true)
}

func (f *writerFixture) awaitRecovery(recovery writerRecovery, wantHeld bool) string {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(f.h.context, eventDeadline)
	defer cancel()
	h := *f.h
	h.context = ctx
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	workerID := recovery.request.WorkerID
	for {
		left := recovery.recoveryFiles()
		status := cliJSON[core.CoordinatorRequest](&h, "status", recovery.request.RequestID)
		r := status.WorktreeRecovery
		if status.WorkerID != workerID || r == nil {
			f.t.Fatalf("worker %s has no recovery status: %+v", workerID, status)
		}
		reason := f.holdReason(workerID)
		if r.Hold != "" && reason != "" {
			if !wantHeld {
				f.t.Fatalf("worker %s is held instead of recovered: %s; %s; %s", workerID, reason, r.Hold, left)
			}
			return reason
		}
		if left == "" && r.Hold == "" && r.GitOperation == "" && r.Unavailable == "" {
			if wantHeld {
				f.t.Fatalf("worker %s recovered, want it held", workerID)
			}
			return ""
		}
		select {
		case <-ctx.Done():
			f.t.Fatalf("worker %s recovery deadline: remaining files %q, status %+v, logged hold %q", workerID, left, r, reason)
		case <-ticker.C:
		}
	}
}

// TestWriterConformanceDelayedRecovery: while one writer's recovery is
// delayed, an independent worker completes, which leaves that recovery
// unfinished. It finishes once released, without repeating the old request.
func TestWriterConformanceDelayedRecovery(t *testing.T) {
	forEachWriter(t, func(t *testing.T, f *writerFixture) {
		first := f.start(f.h, f.write)
		f.completed(f.h, first)
		other := f.start(f.h, f.write)
		f.completed(f.h, other)
		tree := f.tree(first.WorkerID)
		held := f.submit(f.h, first.WorkerID, f.hold)
		f.holdPartial(held)
		pids := f.pids(first.WorkerID)
		if f.processes != nil && len(pids) == 0 {
			t.Fatal("the fixture held a turn but reported no live owned process")
		}
		f.waitDurable(held.RequestID, f.partial)

		f.h.crash()
		recovery := f.watchRecovery(held, tree)
		release := f.delayRecovery(recovery)
		f.h.startService()

		f.completed(f.h, f.submit(f.h, other.WorkerID, writerFollow))
		if recovery.recoveryFiles() == "" {
			t.Fatal("the recovery finished while its Git broker state was locked")
		}
		release()
		f.requireRecovered(recovery)
		f.requireEnded(pids)

		status := cliJSON[testRequest](f.h, "wait", held.RequestID)
		if status.Status != "interrupted" || status.testReceipt != held {
			t.Fatalf("recovered request = %+v, want interrupted", status)
		}
		f.requirePrompts(f.write, f.write, f.hold, writerFollow)
		f.completed(f.h, f.submit(f.h, first.WorkerID, writerRetry))
		f.requirePrompts(f.write, f.write, f.hold, writerFollow, writerRetry)
		if f.actionCount(tree) != 1 {
			t.Errorf("the recovery repeated an action")
		}
	})
}

// TestWriterConformanceUnverifiedOwnerStaysHeld: an attempt record that cannot
// be read leaves the process ownership unresolved. The writer stays held with
// the reason, also for a new request, while its known processes end. Once the
// record is gone, only an explicit new request runs.
func TestWriterConformanceUnverifiedOwnerStaysHeld(t *testing.T) {
	forEachWriter(t, func(t *testing.T, f *writerFixture) {
		first := f.start(f.h, f.write)
		f.completed(f.h, first)
		other := f.start(f.h, f.write)
		f.completed(f.h, other)
		tree := f.tree(first.WorkerID)
		held := f.submit(f.h, first.WorkerID, f.hold)
		f.holdPartial(held)
		pids := f.pids(first.WorkerID)
		if f.processes != nil && len(pids) == 0 {
			t.Fatal("the fixture held a turn but reported no live owned process")
		}
		f.waitDurable(held.RequestID, f.partial)

		f.h.crash()
		recovery := f.watchRecovery(held, tree)
		damaged := filepath.Join(recovery.records, "00000000deadbeef.json")
		if err := os.MkdirAll(recovery.records, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(damaged, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		f.h.startService()

		if reason := f.requireHeld(recovery); !strings.Contains(reason, damaged) {
			t.Errorf("hold reason = %q, want it to name %s", reason, damaged)
		}
		f.requireEnded(pids)
		f.completed(f.h, f.submit(f.h, other.WorkerID, writerFollow))
		refused := f.submit(f.h, first.WorkerID, writerFollow)
		result := cliJSON[testRequest](f.h, "wait", refused.RequestID)
		if result.Status != "failed" || !strings.Contains(result.Error, "may still change its worktree") {
			t.Fatalf("request of the held writer = %+v, want it refused with the reason", result)
		}
		// Only the independent worker's follow-up reached a runtime.
		f.requirePrompts(f.write, f.write, f.hold, writerFollow)
		if _, err := os.Stat(damaged); err != nil {
			t.Fatalf("the unresolved record is gone: %v", err)
		}

		// The maintainer checked the processes and removed the record.
		if err := os.Remove(damaged); err != nil {
			t.Fatal(err)
		}
		f.completed(f.h, f.submit(f.h, first.WorkerID, writerRetry))
		f.requireRecovered(recovery)
		f.requirePrompts(f.write, f.write, f.hold, writerFollow, writerRetry)
		if f.actionCount(tree) != 1 {
			t.Errorf("the recovery repeated an action")
		}
	})
}
