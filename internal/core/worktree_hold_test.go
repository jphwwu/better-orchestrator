package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// holdingBackend is a runtime whose worker leaves something in the worktree
// that cannot be ended as long as held is set, in this service or in the one
// before it. Every request writes a file.
type holdingBackend struct {
	held *atomic.Bool
	runs *atomic.Int32
	// block keeps a request running until it is canceled.
	block bool
}

var errStillWrites = errors.New("a command still writes")

func (holdingBackend) PreparesAtStart() bool { return false }

func (holdingBackend) Open(context.Context, context.Context, worker.Descriptor, string, string) (worker.Session, worker.OpenInfo, error) {
	return nil, worker.OpenInfo{}, errors.New("the fixture opens sessions inside Run")
}

func (b holdingBackend) Run(_ worker.Session, req worker.Request) (worker.Session, string, error) {
	req.PromptSent()
	b.runs.Add(1)
	if err := os.WriteFile(filepath.Join(req.Checkout, "partial.txt"), []byte(req.RequestID), 0o644); err != nil {
		return nil, "", err
	}
	if b.block {
		select {
		case <-req.Cancel.Done():
		case <-req.Service.Done():
		}
	}
	return holdingSession{shutdownSession{reusable: true}, b.held}, "Done.", nil
}

func (b holdingBackend) EndLeftoverProcesses(context.Context, worker.Descriptor) error {
	return holdingSession{held: b.held}.EndWorkerProcesses()
}

type holdingSession struct {
	shutdownSession
	held *atomic.Bool
}

func (s holdingSession) EndWorkerProcesses() error {
	if s.held.Load() {
		return errStillWrites
	}
	return nil
}

func (holdingSession) HoldsWorktree() {}

type holdFixture struct {
	*copilotFixture
	backend holdingBackend
}

func newHoldFixture(t *testing.T, block bool) *holdFixture {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	f := &holdFixture{&copilotFixture{stateDir: t.TempDir(), repo: initStartupTestRepository(t)}, holdingBackend{new(atomic.Bool), new(atomic.Int32), block}}
	gitFixture(t, f.repo, "config", "user.name", "Fixture")
	gitFixture(t, f.repo, "config", "user.email", "fixture@example.invalid")
	f.service = f.open(t)
	f.service.backends.Register(worker.OpenCode, f.backend)
	f.service.backends.Register(worker.Codex, f.backend)
	return f
}

func (f *holdFixture) startWriter(t *testing.T) Receipt {
	t.Helper()
	receipt, err := f.service.Start(StartInput{Repository: f.repo, Runtime: RuntimeOpenCode, Role: writing, Model: "provider/one", Task: "Write."})
	if err != nil {
		t.Fatal(err)
	}
	return receipt
}

func (f *holdFixture) assertHeld(t *testing.T, receipt Receipt, tree Worktree, runs int32) {
	t.Helper()
	next, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Go on."}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	if status := f.wait(t, next.RequestID); status.Status != failed || !strings.Contains(status.Error, errStillWrites.Error()) || status.WIPCommit != "" {
		t.Errorf("next request = %s %q, WIP %q; want it to fail with the reason", status.Status, status.Error, status.WIPCommit)
	}
	if got := f.backend.runs.Load(); got != runs {
		t.Errorf("%d requests ran, want %d", got, runs)
	}
	if head := gitFixture(t, tree.Path, "rev-parse", "HEAD"); head != tree.BaseCommit {
		t.Errorf("HEAD = %s, want no commit", head)
	}
	if _, err := f.service.StartIndependentReview(t.Context(), ReviewRequestInput{
		RequestID: next.RequestID, Reviewer: ReviewerOptions{Runtime: RuntimeOpenCode, Model: "provider/one"},
	}); err == nil || !strings.Contains(err.Error(), errStillWrites.Error()) {
		t.Errorf("review = %v, want the reason", err)
	}
	run, err := f.service.workerLocked(receipt.WorkerID)
	if err != nil {
		t.Fatal(err)
	}
	if kept := f.service.removeUnchangedWorktree(t.Context(), run, nil); kept == "" {
		t.Error("the worktree was removed")
	}
}

// Nothing happens in a worktree that something may still change.
func TestWorktreeStaysUntouchedWhileACommandMayStillRun(t *testing.T) {
	f := newHoldFixture(t, false)
	f.backend.held.Store(true)
	receipt := f.startWriter(t)
	status := f.wait(t, receipt.RequestID)
	tree := f.worktree(t, receipt.WorkerID)
	if status.Status != failed || !strings.Contains(status.Error, errStillWrites.Error()) {
		t.Fatalf("request = %s %q, want the failure", status.Status, status.Error)
	}
	if status.WIPCommit != "" || !strings.Contains(status.WIPMessage, "could not confirm") {
		t.Errorf("WIP = %q %q, want none with the reason", status.WIPCommit, status.WIPMessage)
	}
	f.assertHeld(t, receipt, tree, 1)

	f.backend.held.Store(false)
	next, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Go on."}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	if status := f.wait(t, next.RequestID); status.Status != completed || f.backend.runs.Load() != 2 {
		t.Errorf("request after the end = %s %q, %d runs", status.Status, status.Error, f.backend.runs.Load())
	}
}

// A command can also outlive the service.
func TestWorktreeStaysUntouchedWhileACommandOfTheDeadServiceRuns(t *testing.T) {
	f := newHoldFixture(t, false)
	receipt := f.startWriter(t)
	f.wait(t, receipt.RequestID)
	tree := f.worktree(t, receipt.WorkerID)
	f.reopen(t, func() { f.backend.held.Store(true) })
	f.service.backends.Register(worker.OpenCode, f.backend)
	f.assertHeld(t, receipt, tree, 1)
}

// The removal of an unchanged worktree asks too.
func TestHeldWorktreeIsNotRemoved(t *testing.T) {
	f := newHoldFixture(t, false)
	f.backend.held.Store(true)
	receipt := f.startWriter(t)
	f.wait(t, receipt.RequestID)
	tree := f.worktree(t, receipt.WorkerID)
	if err := os.Remove(filepath.Join(tree.Path, "partial.txt")); err != nil {
		t.Fatal(err)
	}
	f.service.mu.Lock()
	run, err := f.service.workerLocked(receipt.WorkerID)
	f.service.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if kept := f.service.removeUnchangedWorktree(t.Context(), run, nil); !strings.Contains(kept, errStillWrites.Error()) {
		t.Errorf("removal = %q, want the reason", kept)
	}
	f.backend.held.Store(false)
	if kept := f.service.removeUnchangedWorktree(t.Context(), run, nil); kept != "" {
		t.Errorf("removal after the end = %q", kept)
	}
}

func TestHeldWorktreeIsNotHandedOver(t *testing.T) {
	f := newHoldFixture(t, true)
	f.backend.held.Store(true)
	receipt := f.startWriter(t)
	pollCondition(t, func() bool { return f.backend.runs.Load() == 1 })
	result, err := f.service.RestartRequest(t.Context(), RestartInput{RequestID: receipt.RequestID, Model: "provider/two"})
	if err != nil || result.WorkerID != "" || !strings.Contains(result.Message, errStillWrites.Error()) || result.WIPCommit != "" {
		t.Errorf("restart = %+v, %v; want no new worker and the reason", result, err)
	}
	if f.backend.runs.Load() != 1 {
		t.Error("a new worker ran in the worktree")
	}
}
