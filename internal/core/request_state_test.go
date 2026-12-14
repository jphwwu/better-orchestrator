package core

import (
	"path/filepath"
	"testing"
)

func TestFailedWorkerSaveKeepsThePreviousOwner(t *testing.T) {
	state := newRequestState(t.TempDir())
	run := &workerRun{worker: Worker{ID: "worker", Role: readOnly, LatestRequestID: "request_first", RequestIDs: []string{"request_first"}}}
	state.workers = append(state.workers, run)
	state.indexRequestLocked(&requestRun{request: Request{
		Receipt: Receipt{RequestID: "request_first", WorkerID: "worker"}, Sequence: 1, Sender: Coordinator, Status: completed,
	}})
	owner := run.worker
	owner.OwnerID = "original"
	if err := state.saveWorker(run, owner); err != nil {
		t.Fatal(err)
	}
	defer blockStateWrites(&state)()
	owner.OwnerID = "replacement"
	if err := state.saveWorker(run, owner); err == nil {
		t.Fatal("worker save succeeded without a state directory")
	}
	if run.worker.OwnerID != "original" {
		t.Fatalf("failed save transferred the worker to %q", run.worker.OwnerID)
	}
}

// Point the state at a missing directory for one transition. The previous
// records stay readable for a simulated restart.
func blockStateWrites(state *requestState) func() {
	dir := state.stateDir
	state.stateDir = filepath.Join(dir, "missing")
	return func() { state.stateDir = dir }
}

func TestFailedCleanupSaveKeepsTheFailedStartsOwnedSession(t *testing.T) {
	state := newRequestState(t.TempDir())
	w := Worker{ID: "worker", Role: readOnly, StartupFailed: true, LatestRequestID: "request_first", NativeSessionID: "original"}
	state.failedStarts = map[string]Worker{w.ID: w}
	state.indexRequestLocked(&requestRun{request: Request{
		Receipt: Receipt{RequestID: w.LatestRequestID, WorkerID: w.ID}, Sequence: 1, Sender: Coordinator, Status: failed,
	}})
	defer blockStateWrites(&state)()
	w.NativeSessionID = ""
	if err := state.saveFailedStart(w); err == nil {
		t.Fatal("cleanup save succeeded without a state directory")
	}
	if got := state.failedStarts[w.ID].NativeSessionID; got != "original" {
		t.Fatalf("failed save left session %q, want original", got)
	}
}
