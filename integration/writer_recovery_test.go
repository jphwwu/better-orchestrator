package integration

import (
	"context"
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

	"github.com/jphwwu/better-orchestrator/internal/runtimeowner"
)

// A restarted service recovers each writer in a background run of its own: it
// ends what the attempt records of that writer name, removes the records, and
// then settles the Git broker's state in that writer's Git directory. What
// another worker completes says nothing about that run.
//
// The run ends in one of two states. Recovered: none of the crashed service's
// attempt records is left, and the unfinished Git broker setup that the test
// leaves behind is cleared. Held:
// the service logs why the writer's worktree stays held. Neither within the
// deadline fails the test.

// writerRecovery is what shows the recovery of one writer.
type writerRecovery struct {
	workerID string
	// records holds the writer's attempt records. state is the Git broker's
	// directory in the writer's Git directory, and marker the file of the
	// unfinished setup in it.
	records, state, marker string
	// left are the records the crashed service left. A later request of the
	// writer makes its own, which are no part of this recovery.
	left []string
}

// watchRecovery leaves an unfinished Git broker setup for the writer, as a
// service that ended during one does. Call it while no service runs.
func (f *writerFixture) watchRecovery(workerID string, tree workerCheckout) writerRecovery {
	f.t.Helper()
	state := filepath.Join(tree.GitDir, "better-orchestrator-git")
	recovery := writerRecovery{
		workerID: workerID,
		records:  runtimeowner.Directory(f.h.stateDir, workerID),
		state:    state, marker: filepath.Join(state, "owner"),
	}
	if err := os.MkdirAll(state, 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(recovery.marker, nil, 0o600); err != nil {
		f.t.Fatal(err)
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

// unrecovered describes what the writer's recovery has left to do, or is empty
// when it is complete.
func (f *writerFixture) unrecovered(recovery writerRecovery) string {
	ids, listErr := runtimeowner.Pending(recovery.records)
	ids = slices.DeleteFunc(ids, func(id string) bool { return !slices.Contains(recovery.left, id) })
	_, markerErr := os.Lstat(recovery.marker)
	if listErr == nil && len(ids) == 0 && errors.Is(markerErr, os.ErrNotExist) {
		return ""
	}
	return fmt.Sprintf("attempt records %v (list error: %v), Git broker setup left: %t (%v)", ids, listErr, markerErr == nil, markerErr)
}

// holdReason is the service's logged reason for holding the writer's worktree,
// or empty when it logged none.
func (f *writerFixture) holdReason(workerID string) string {
	f.t.Helper()
	log := readFile(f.t, filepath.Join(f.h.stateDir, "service.log"))
	for line := range strings.SplitSeq(log, "\n") {
		if strings.Contains(line, "worker "+workerID+": something of the worker's earlier request may still change its worktree") {
			return line
		}
	}
	return ""
}

// requireRecovered waits until each writer's own recovery is complete. A held
// writer fails at once with the service's reason.
func (f *writerFixture) requireRecovered(recoveries ...writerRecovery) {
	f.t.Helper()
	for _, recovery := range recoveries {
		f.awaitRecovery(recovery, func(left string) bool {
			if left == "" {
				return true
			}
			if reason := f.holdReason(recovery.workerID); reason != "" {
				f.t.Fatalf("worker %s is held instead of recovered: %s; %s", recovery.workerID, reason, left)
			}
			return false
		})
	}
}

// requireHeld waits until the service reports that it holds the writer.
func (f *writerFixture) requireHeld(recovery writerRecovery) string {
	f.t.Helper()
	var reason string
	f.awaitRecovery(recovery, func(left string) bool {
		reason = f.holdReason(recovery.workerID)
		if reason == "" && left == "" {
			f.t.Fatalf("worker %s recovered, want it held", recovery.workerID)
		}
		return reason != ""
	})
	return reason
}

func (f *writerFixture) awaitRecovery(recovery writerRecovery, done func(left string) bool) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(f.t.Context(), eventDeadline)
	defer cancel()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		left := f.unrecovered(recovery)
		if done(left) {
			return
		}
		select {
		case <-ctx.Done():
			f.t.Fatalf("worker %s neither recovered nor reported the expected hold within %s: %s", recovery.workerID, eventDeadline, left)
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
		recovery := f.watchRecovery(first.WorkerID, tree)
		release := f.delayRecovery(recovery)
		f.h.startService()

		f.completed(f.h, f.submit(f.h, other.WorkerID, writerFollow))
		if f.unrecovered(recovery) == "" {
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
		recovery := f.watchRecovery(first.WorkerID, tree)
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
