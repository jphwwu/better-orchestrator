package core

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRuntimeCleanupOfClosedUnownedWorker(t *testing.T) {
	s := newService(t.Context(), t.TempDir(), "", "")
	w := Worker{ID: "worker", RequestIDs: []string{"request"}}
	run := &workerRun{worker: w, stopped: make(chan struct{})}
	request := &requestRun{request: Request{Receipt: Receipt{WorkerID: w.ID}, Status: completed}}
	s.workers = []*workerRun{run}
	s.requests[w.RequestIDs[0]] = request

	if s.runtimeDataUnused(w.ID) {
		t.Fatal("an open worker can still be claimed")
	}
	run.worker.Closed = true
	if s.runtimeDataUnused(w.ID) {
		t.Fatal("the runtime is still closing")
	}
	close(run.stopped)
	if !s.runtimeDataUnused(w.ID) || request.request.delivered {
		t.Fatal("a closed shared worker with no owner should be eligible without an acknowledgment")
	}

	request.unrecordedEnd = true
	if s.runtimeDataUnused(w.ID) {
		t.Fatal("the result was not saved")
	}
	request.unrecordedEnd = false
	s.privateSession = true
	if s.runtimeDataUnused(w.ID) {
		t.Fatal("the private session can still acknowledge the result")
	}
}

func TestRuntimeCleanupOfFailedAdoptedWriter(t *testing.T) {
	s := newService(t.Context(), t.TempDir(), "", "")
	dir := t.TempDir()
	owner := filepath.Join(dir, worktreeOwnerFile)
	if err := os.WriteFile(owner, []byte("foreign"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := Worker{ID: "new", Runtime: RuntimeCopilot, Role: writing, StartupFailed: true,
		AdoptedFrom: "old", Worktree: &Worktree{GitDir: dir}, RequestIDs: []string{"request"}}
	request := &requestRun{request: Request{Receipt: Receipt{WorkerID: w.ID}, Status: failed, delivered: true}}
	s.requests[w.RequestIDs[0]] = request

	if err := giveBackAdoptedWorktree(&w); err == nil {
		t.Fatal("returned a worktree with an unexpected owner")
	}
	s.failedStarts[w.ID] = w
	if s.runtimeDataUnused(w.ID) {
		t.Fatal("a failed return must retain the attempt")
	}
	legacy := w
	legacy.Worktree = nil
	s.failedStarts[w.ID] = legacy
	if s.runtimeDataUnused(w.ID) {
		t.Fatal("a missing legacy worktree pointer does not prove a return")
	}
	if err := os.WriteFile(owner, []byte(w.ID), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := giveBackAdoptedWorktree(&w); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(owner); err != nil || string(data) != w.AdoptedFrom {
		t.Fatalf("owner after return = %q, %v", data, err)
	}
	s.failedStarts[w.ID] = w
	if !s.runtimeDataUnused(w.ID) || w.WorktreeRemoved {
		t.Fatal("a returned worktree should allow collection while keeping its registration")
	}
	request.request.delivered = false
	s.privateSession = true
	if s.runtimeDataUnused(w.ID) {
		t.Fatal("the failed reply still needs acknowledgment")
	}
}
