package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	// plain makes the session offer ProcessEnder only, like Codex
	// and Claude Code sessions, which have no HoldsWorktree.
	plain bool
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
	if b.plain {
		return enderOnlySession{shutdownSession{reusable: true}, b.held}, "Done.", nil
	}
	return holdingSession{shutdownSession{reusable: true}, b.held}, "Done.", nil
}

func (b holdingBackend) EndLeftoverProcesses(_ context.Context, d worker.Descriptor) error {
	if d.ReadDirectories != nil || d.StateDirectories != nil || d.Repository != "" {
		return errors.New("the descriptor was built from more than the start of the service fixes")
	}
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

// enderOnlySession can end its worker's processes but does not implement
// worker.WorktreeHolder.
type enderOnlySession struct {
	shutdownSession
	held *atomic.Bool
}

func (s enderOnlySession) EndWorkerProcesses() error {
	return holdingSession{held: s.held}.EndWorkerProcesses()
}

type holdFixture struct {
	*copilotFixture
	backend holdingBackend
}

func newHoldFixture(t *testing.T, block bool) *holdFixture {
	t.Helper()
	return newHoldFixtureOf(t, holdingBackend{new(atomic.Bool), new(atomic.Int32), block, false})
}

func newHoldFixtureOf(t *testing.T, backend holdingBackend) *holdFixture {
	t.Helper()
	f := &holdFixture{&copilotFixture{stateDir: t.TempDir(), repo: initStartupTestRepository(t)}, backend}
	gitFixture(t, f.repo, "config", "user.name", "Fixture")
	gitFixture(t, f.repo, "config", "user.email", "fixture@example.invalid")
	// Before a service starts: it looks for what is left at once.
	replaceBackends(t, f.stateDir, func(s *Service, previous func(*Service) *worker.Registry) *worker.Registry {
		registry := previous(s)
		registry.Register(worker.OpenCode, f.backend)
		registry.Register(worker.Codex, f.backend)
		return registry
	})
	f.service = f.open(t)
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
	if status, err := f.service.Status(next.RequestID); err != nil || status.WorktreeOutcome != "unknown" || status.Commits != nil || status.Uncommitted != nil {
		t.Errorf("outcome = %+v, %v; want nothing read from the worktree", status.RequestWorktreeOutcome, err)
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
	t.Parallel()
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
	t.Parallel()
	f := newHoldFixture(t, false)
	receipt := f.startWriter(t)
	f.wait(t, receipt.RequestID)
	tree := f.worktree(t, receipt.WorkerID)
	f.reopen(t, func() { f.backend.held.Store(true) })
	f.assertHeld(t, receipt, tree, 1)
}

// The removal of an unchanged worktree asks too.
func TestHeldWorktreeIsNotRemoved(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

// A request that is canceled before its turn starts reads no worktree that is
// held either.
func TestCanceledRequestInAHeldWorktreeNamesTheReason(t *testing.T) {
	f := newHoldFixture(t, false)
	f.backend.held.Store(true)
	receipt := f.startWriter(t)
	f.wait(t, receipt.RequestID)
	previous := afterRequestTaken
	t.Cleanup(func() { afterRequestTaken = previous })
	afterRequestTaken = func(run *workerRun, request *requestRun) {
		f.service.mu.Lock()
		defer f.service.mu.Unlock()
		if _, err := f.service.cancelLocked(run, CancelSource{Source: CancelFromTUI}, true); err != nil {
			t.Error(err)
		}
	}
	next, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Go on."}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	status := f.wait(t, next.RequestID)
	if status.Status != failed || !strings.Contains(status.Error, errStillWrites.Error()) || status.WIPCommit != "" || !strings.Contains(status.WIPMessage, "may still change") {
		t.Errorf("request = %s %q, WIP %q %q; want the reason and no commit", status.Status, status.Error, status.WIPCommit, status.WIPMessage)
	}
	if status.WorktreeOutcome != "unknown" || status.Uncommitted != nil {
		t.Errorf("outcome = %+v, want it unknown", status.RequestWorktreeOutcome)
	}
}

// waitingHolder counts how often it is asked, and lets the test answer.
type waitingHolder struct {
	shutdownSession
	asked  atomic.Int32
	answer chan struct{}
}

func (h *waitingHolder) EndWorkerProcesses() error {
	h.asked.Add(1)
	<-h.answer
	return nil
}

func (*waitingHolder) HoldsWorktree() {}

// A second look would end the processes of the request the first one let start.
func TestOnlyOneCallerSettlesAWorktreeAtATime(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, false)
	holder := &waitingHolder{answer: make(chan struct{})}
	run := &workerRun{worker: Worker{ID: "worker-a", Runtime: RuntimeOpenCode}, holder: holder, unconfirmed: true}
	settled := make(chan error, 2)
	for range 2 {
		go func() { settled <- f.service.settleWorktree(t.Context(), run, nil) }()
	}
	pollCondition(t, func() bool { return holder.asked.Load() > 0 })
	holder.answer <- struct{}{}
	if err := <-settled; err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-settled:
		if err != nil {
			t.Fatal(err)
		}
	case holder.answer <- struct{}{}:
		<-settled
	}
	if got := holder.asked.Load(); got != 1 {
		t.Errorf("the session was asked %d times, want once", got)
	}
}

// recordingHolder notes in which order the service asks it.
type recordingHolder struct {
	shutdownSession
	mu    *sync.Mutex
	calls *[]string
}

func (h recordingHolder) note(call string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	*h.calls = append(*h.calls, call)
}

func (h recordingHolder) EndWorkerProcesses() error { h.note("end"); return nil }
func (recordingHolder) HoldsWorktree()              {}
func (h recordingHolder) KeepRecord(context.Context, string, string) (worker.RuntimeRecord, error) {
	h.note("record")
	return worker.RuntimeRecord{}, errors.New("the fixture keeps none")
}

func TestRuntimeRecordIsReadAfterTheProcessesEnded(t *testing.T) {
	t.Parallel()
	var calls []string
	session := recordingHolder{shutdownSession{reusable: true}, &sync.Mutex{}, &calls}
	f, _ := startFailingWriter(t, writerInput(worker.CommitAuto), session)
	f.finish()
	session.mu.Lock()
	defer session.mu.Unlock()
	if !slices.Equal(calls, []string{"end", "record"}) {
		t.Errorf("calls = %q", calls)
	}
}

// A worker is checked with its runtime's adapter, also while that is off, or
// not at all.
func TestLeftoversAreCheckedWithTheRuntimeSwitchedOffAndRefusedWithoutIt(t *testing.T) {
	t.Parallel()
	service := capabilityService(t, nil)
	w := Worker{ID: "worker-a", Runtime: RuntimeCopilot}
	if home := service.workerDescriptor(w).RuntimeHome; home == "" {
		t.Error("the home of a worker is unknown while its runtime is off")
	}
	run := &workerRun{worker: w, leftovers: service.leftoversOf(w)}
	if run.leftovers == nil {
		t.Fatal("nobody looks for what a Copilot worker left")
	}
	if err := service.settleWorktree(t.Context(), run, nil); err != nil || run.leftovers != nil {
		t.Errorf("settle = %v", err)
	}
	service.backends = worker.NewRegistry()
	run.leftovers = service.leftoversOf(w)
	if err := service.settleWorktree(t.Context(), run, nil); err == nil || !strings.Contains(err.Error(), "no Copilot CLI runtime") || run.leftovers == nil {
		t.Errorf("settle without the runtime = %v, want a refusal", err)
	}
}

// Nobody ends the processes of a request another one let start.
func TestSettlementLeavesAWorkingWorkerAlone(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, false)
	holder := &waitingHolder{}
	own := &requestRun{}
	run := &workerRun{worker: Worker{ID: "worker-a", Runtime: RuntimeOpenCode}, holder: holder, unconfirmed: true, active: own}
	if err := f.service.settleWorktree(t.Context(), run, nil); !errors.Is(err, errWorkerWorks) || holder.asked.Load() != 0 {
		t.Errorf("settle = %v after %d questions, want it refused", err, holder.asked.Load())
	}
}

// endingSession is a session whose process ends between two requests, or with
// the cancel, and whose commands go on then.
type endingSession struct {
	shutdownSession
	ended *atomic.Bool
	held  *atomic.Bool
	// closes makes the close end the process.
	closes bool
	// startLeft says that the start left a command already.
	startLeft bool
}

func (s endingSession) Reusable() bool { return !s.ended.Load() && !s.closes }
func (s endingSession) Close()         { s.ended.Store(true) }
func (s endingSession) EndWorkerProcesses() error {
	if (s.ended.Load() || s.startLeft) && s.held.Load() {
		return errStillWrites
	}
	return nil
}
func (endingSession) HoldsWorktree() {}
func (s endingSession) WaitForWork(wake <-chan struct{}) bool {
	for s.Reusable() {
		select {
		case <-wake:
			return s.Reusable()
		case <-time.After(5 * time.Millisecond):
		}
	}
	return false
}

type endingBackend struct {
	holdingBackend
	session endingSession
}

func (b endingBackend) Run(_ worker.Session, req worker.Request) (worker.Session, string, error) {
	_, reply, err := b.holdingBackend.Run(nil, req)
	return b.session, reply, err
}

func (f *holdFixture) useEndingSession(t *testing.T, closes bool) endingSession {
	session := endingSession{ended: new(atomic.Bool), held: f.backend.held, closes: closes}
	f.service.backends.Register(worker.OpenCode, endingBackend{f.backend, session})
	t.Cleanup(session.Close)
	return session
}

// The end of the process between two requests holds the worktree as one
// during a request does.
func TestSessionThatEndedBetweenRequestsHoldsTheWorktree(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, false)
	session := f.useEndingSession(t, false)
	f.backend.held.Store(true)
	receipt := f.startWriter(t)
	if status := f.wait(t, receipt.RequestID); status.Status != completed {
		t.Fatalf("request = %s %q", status.Status, status.Error)
	}
	tree := f.worktree(t, receipt.WorkerID)
	session.ended.Store(true)
	if _, err := f.service.StartIndependentReview(t.Context(), ReviewRequestInput{
		RequestID: receipt.RequestID, Reviewer: ReviewerOptions{Runtime: RuntimeOpenCode, Model: "provider/one"},
	}); err == nil || !strings.Contains(err.Error(), errStillWrites.Error()) {
		t.Errorf("review = %v, want the reason", err)
	}
	f.assertHeld(t, receipt, tree, 1)
}

// The session ends only with the cancel, after its processes were ended, and
// leaves some all the same.
func TestSessionThatEndsWithTheCancelGetsNoWIPCommitWhileItsCommandsRun(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, true)
	f.useEndingSession(t, true)
	f.backend.held.Store(true)
	receipt := f.startWriter(t)
	pollCondition(t, func() bool { return f.backend.runs.Load() == 1 })
	if _, err := f.service.Cancel(receipt.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	status := f.wait(t, receipt.RequestID)
	if status.Status != failed || status.WIPCommit != "" || !strings.Contains(status.Error, errStillWrites.Error()) || status.WorktreeOutcome != "unknown" {
		t.Errorf("request = %s %q, WIP %q, outcome %q; want the reason and no commit", status.Status, status.Error, status.WIPCommit, status.WorktreeOutcome)
	}
}

// Nothing is read for the record while something can still write there.
func TestRuntimeRecordIsLeftOutWhileAProcessMayStillRun(t *testing.T) {
	t.Parallel()
	var calls []string
	session := recordingHolder{shutdownSession{reusable: true}, &sync.Mutex{}, &calls}
	f, _ := startFailingWriter(t, writerInput(worker.CommitAuto), unendedHolder{session})
	status := f.finish()
	session.mu.Lock()
	defer session.mu.Unlock()
	if slices.Contains(calls, "record") {
		t.Errorf("calls = %q, want no record read", calls)
	}
	if record := f.recorded().RuntimeRecord; record == nil || !strings.Contains(record.Error, "may still run") || record.Path != "" {
		t.Errorf("record = %+v of a %s request, want the reason", record, status.Status)
	}
}

type unendedHolder struct{ recordingHolder }

func (h unendedHolder) EndWorkerProcesses() error { return errStillWrites }

// unopenedBackend is a runtime whose session does not open, and whose process
// leaves something running that held tells.
type unopenedBackend struct{ holdingBackend }

func (unopenedBackend) PreparesAtStart() bool { return true }

func (unopenedBackend) Open(context.Context, context.Context, worker.Descriptor, string, string) (worker.Session, worker.OpenInfo, error) {
	return nil, worker.OpenInfo{}, errors.New("the runtime did not open")
}

// The worktree of a failed start goes only once nothing can write in it.
func TestFailedStartKeepsItsWorktreeWhileItsCommandsRun(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, false)
	f.service.backends.Register(worker.OpenCode, unopenedBackend{f.backend})
	f.backend.held.Store(true)
	receipt := f.startWriter(t)
	status := f.wait(t, receipt.RequestID)
	if status.Status != failed || !strings.Contains(status.Error, "did not open") || !strings.Contains(status.Error, errStillWrites.Error()) {
		t.Errorf("start = %s %q, want both reasons", status.Status, status.Error)
	}
	root, err := f.service.worktreeRoot()
	if err != nil {
		t.Fatal(err)
	}
	tree := filepath.Join(root, receipt.WorkerID)
	if _, err := os.Stat(tree); err != nil {
		t.Fatalf("the worktree is gone: %v", err)
	}
	f.reopen(t, func() { f.backend.held.Store(false) })
	pollCondition(t, func() bool { _, err := os.Stat(tree); return errors.Is(err, os.ErrNotExist) })
}

// A handover that fails gives the worktree back together with what the new
// worker's start left in it, also for a cleanup without the service.
func TestWorktreeGivenBackWaitsForTheFailedStart(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, true)
	left := new(atomic.Bool)
	left.Store(true)
	adopter := unopenedBackend{holdingBackend{left, new(atomic.Int32), false, false}}
	f.service.backends.Register(worker.Codex, adopter)
	receipt := f.startWriter(t)
	pollCondition(t, func() bool { return f.backend.runs.Load() == 1 })
	result, err := f.service.RestartRequest(t.Context(), RestartInput{RequestID: receipt.RequestID, Runtime: RuntimeCodex, Model: "gpt-6.2-sol"})
	if err != nil || !strings.Contains(result.Message, "did not start") {
		t.Fatalf("restart = %+v, %v; want the failed start", result, err)
	}
	next, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Go on."}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	if status := f.wait(t, next.RequestID); status.Status != failed || !strings.Contains(status.Error, errStillWrites.Error()) || f.backend.runs.Load() != 1 {
		t.Errorf("next request = %s %q after %d runs, want it refused", status.Status, status.Error, f.backend.runs.Load())
	}

	tree := f.worktree(t, receipt.WorkerID)
	if err := f.service.CloseWorker(t.Context(), receipt.WorkerID); err != nil {
		t.Fatal(err)
	}
	f.stop()
	f.service.WaitForShutdown()
	// Merged work can go with the archive.
	gitFixture(t, f.repo, "merge", "-q", "--ff-only", tree.Branch)
	replaceBackends(t, f.stateDir, func(s *Service, previous func(*Service) *worker.Registry) *worker.Registry {
		registry := previous(s)
		registry.Register(worker.Codex, adopter)
		return registry
	})
	cleanup := NewArchivedCleanup(f.stateDir, receipt.WorkerID)
	remove := func() error {
		preview, err := cleanup.Preview(t.Context())
		if err != nil || preview.Blocked != "" {
			t.Fatalf("preview = %+v, %v", preview, err)
		}
		_, err = cleanup.Remove(t.Context(), preview.Token)
		return err
	}
	if err := remove(); err == nil || !strings.Contains(err.Error(), errStillWrites.Error()) {
		t.Errorf("offline removal = %v, want the reason", err)
	}
	left.Store(false)
	if err := remove(); err != nil {
		t.Errorf("offline removal after the end = %v", err)
	}
}

// openedBackend opens its session with the start, as Copilot does.
type openedBackend struct{ endingBackend }

func (openedBackend) PreparesAtStart() bool { return true }

func (b openedBackend) Open(context.Context, context.Context, worker.Descriptor, string, string) (worker.Session, worker.OpenInfo, error) {
	return b.session, worker.OpenInfo{}, nil
}

// A session that ended before its first turn, or because of what the service
// found before a turn, holds the worktree as one after a turn does.
func TestSessionThatEndsWithoutATurnHoldsTheWorktree(t *testing.T) {
	for name, test := range map[string]struct {
		// change ends the session before the turn of a request.
		change func(t *testing.T, f *holdFixture, run *workerRun, session endingSession)
		// follow says that this happens to a second request.
		follow bool
		want   string
		// startLeft says that the session goes on and its start left something.
		startLeft bool
	}{
		"canceled right after the start": {func(t *testing.T, f *holdFixture, run *workerRun, session endingSession) {
			f.service.mu.Lock()
			defer f.service.mu.Unlock()
			if _, err := f.service.cancelLocked(run, CancelSource{Source: CancelFromTUI}, true); err != nil {
				t.Error(err)
			}
			session.Close()
		}, false, "", false},
		"canceled after a start that left a command": {func(t *testing.T, f *holdFixture, run *workerRun, _ endingSession) {
			f.service.mu.Lock()
			defer f.service.mu.Unlock()
			if _, err := f.service.cancelLocked(run, CancelSource{Source: CancelFromTUI}, true); err != nil {
				t.Error(err)
			}
		}, false, "", true},
		"worktree of another worker": {func(t *testing.T, f *holdFixture, run *workerRun, _ endingSession) {
			f.service.mu.Lock()
			tree := *run.worker.Worktree
			f.service.mu.Unlock()
			if err := adoptWorktree(tree, "worker-other"); err != nil {
				t.Error(err)
			}
		}, false, "verify worker checkout", false},
		"reopened for another model": {func(_ *testing.T, f *holdFixture, run *workerRun, _ endingSession) {
			f.service.mu.Lock()
			defer f.service.mu.Unlock()
			run.reopenSession = true
		}, true, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newHoldFixture(t, false)
			session := f.useEndingSession(t, false)
			session.startLeft = test.startLeft
			f.service.backends.Register(worker.OpenCode, openedBackend{endingBackend{f.backend, session}})
			f.backend.held.Store(true)
			previous := afterRequestTaken
			t.Cleanup(func() { afterRequestTaken = previous })
			taken := 0
			afterRequestTaken = func(run *workerRun, _ *requestRun) {
				if taken++; taken == 2 == test.follow {
					test.change(t, f, run, session)
				}
			}
			receipt := f.startWriter(t)
			runs := int32(0)
			if test.follow {
				f.wait(t, receipt.RequestID)
				runs = 1
				next, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Go on."}, Coordinator)
				if err != nil {
					t.Fatal(err)
				}
				receipt = next
			}
			status := f.wait(t, receipt.RequestID)
			if status.Status != failed || !strings.Contains(status.Error, errStillWrites.Error()) || !strings.Contains(status.Error, test.want) {
				t.Errorf("request = %s %q, want the reason", status.Status, status.Error)
			}
			if status.WIPCommit != "" || status.WorktreeOutcome != "unknown" || f.backend.runs.Load() != runs {
				t.Errorf("WIP %q, outcome %q after %d runs; want nothing done in the worktree", status.WIPCommit, status.WorktreeOutcome, f.backend.runs.Load())
			}
		})
	}
}

// The close ends the session, and the worktree waits for what that leaves.
func TestClosedWorkerKeepsItsWorktreeWhileItsCommandsRun(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, false)
	f.useEndingSession(t, false)
	receipt := f.startWriter(t)
	if status := f.wait(t, receipt.RequestID); status.Status != completed {
		t.Fatalf("request = %s %q", status.Status, status.Error)
	}
	tree := f.worktree(t, receipt.WorkerID)
	if err := os.Remove(filepath.Join(tree.Path, "partial.txt")); err != nil {
		t.Fatal(err)
	}
	f.backend.held.Store(true)
	if err := f.service.CloseWorker(t.Context(), receipt.WorkerID); err != nil {
		t.Fatal(err)
	}
	remove := func() error {
		var preview CleanupPreview
		pollCondition(t, func() bool {
			var err error
			preview, err = f.service.PreviewCleanup(receipt.WorkerID)
			return err == nil && preview.Blocked == ""
		})
		_, err := f.service.RemoveWorktree(receipt.WorkerID, preview.Token)
		return err
	}
	if err := remove(); err == nil || !strings.Contains(err.Error(), errStillWrites.Error()) {
		t.Errorf("removal = %v, want the reason", err)
	}
	if _, err := os.Stat(tree.Path); err != nil {
		t.Fatalf("the worktree is gone: %v", err)
	}
	f.backend.held.Store(false)
	if err := remove(); err != nil {
		t.Errorf("removal after the end = %v", err)
	}
}

// A session that offers ProcessEnder but not WorktreeHolder (Codex or Claude
// Code) holds the worktree after an unconfirmed end just like one that does.
func TestEnderOnlySessionHoldsWorktreeAfterUnconfirmedEnd(t *testing.T) {
	t.Parallel()
	f := newHoldFixtureOf(t, holdingBackend{new(atomic.Bool), new(atomic.Int32), false, true})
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

	// A late confirmation releases the worktree, also after the handle closed.
	f.backend.held.Store(false)
	next, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Go on."}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	if status := f.wait(t, next.RequestID); status.Status != completed || f.backend.runs.Load() != 2 {
		t.Errorf("request after the end = %s %q, %d runs", status.Status, status.Error, f.backend.runs.Load())
	}
}

// A confirmed end of an ender-only session holds nothing.
func TestEnderOnlySessionWithConfirmedEndHoldsNothing(t *testing.T) {
	t.Parallel()
	f := newHoldFixtureOf(t, holdingBackend{new(atomic.Bool), new(atomic.Int32), false, true})
	receipt := f.startWriter(t)
	f.wait(t, receipt.RequestID)
	f.service.mu.Lock()
	run, err := f.service.workerLocked(receipt.WorkerID)
	held := run != nil && run.holder != nil
	f.service.mu.Unlock()
	if err != nil || held {
		t.Errorf("holder set = %v, %v; want none after a confirmed end", held, err)
	}
}

// A disconnected adapter no longer accepts requests. Only Close checks
// whether its own helpers, spared by the turn sweep, have exited.
type disconnectedWriter struct {
	endingSession
	disconnected atomic.Bool
}

func (s *disconnectedWriter) Reusable() bool {
	return !s.disconnected.Load() && s.endingSession.Reusable()
}

type disconnectingBackend struct {
	holdingBackend
	first *disconnectedWriter
}

func (b disconnectingBackend) Run(current worker.Session, req worker.Request) (worker.Session, string, error) {
	session, reply, err := b.holdingBackend.Run(current, req)
	if b.runs.Load() == 1 {
		session = b.first
	}
	return session, reply, err
}

func TestQueuedRequestWaitsForReleaseOfDisconnectedWriter(t *testing.T) {
	f := newHoldFixture(t, false)
	session := &disconnectedWriter{endingSession: endingSession{ended: new(atomic.Bool), held: f.backend.held}}
	t.Cleanup(session.Close)
	f.service.backends.Register(worker.OpenCode, disconnectingBackend{f.backend, session})
	f.backend.held.Store(true)
	previous := afterRequestTaken
	t.Cleanup(func() { afterRequestTaken = previous })
	afterRequestTaken = func(*workerRun, *requestRun) {
		if f.backend.runs.Load() == 1 {
			// Disconnect after the worker wakes, before the queued request's
			// first worktree check and before PrepareSessionForRequest.
			session.disconnected.Store(true)
		}
	}
	first := f.startWriter(t)
	if status := f.wait(t, first.RequestID); status.Status != completed {
		t.Fatalf("first request = %s %q", status.Status, status.Error)
	}
	f.assertHeld(t, first, f.worktree(t, first.WorkerID), 1)
	f.backend.held.Store(false)
	next, err := f.service.Submit(SubmitInput{WorkerID: first.WorkerID, Task: "Go on."}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	if status := f.wait(t, next.RequestID); status.Status != completed || f.backend.runs.Load() != 2 {
		t.Fatalf("retry after release = %s %q, runs = %d", status.Status, status.Error, f.backend.runs.Load())
	}
}
