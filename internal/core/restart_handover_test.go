package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// startHeldRestartFixture starts a writer whose canceled turn ends only when
// the returned function is called.
func startHeldRestartFixture(t *testing.T) (*restartFixture, func()) {
	t.Helper()
	hold := make(chan struct{})
	var released bool
	release := func() {
		if !released {
			released = true
			close(hold)
		}
	}
	f := startRestartFixtureWith(t, writing, restartBackend{runs: make(chan restartRun, 4), hold: hold})
	t.Cleanup(release)
	return f, release
}

type restartOutcome struct {
	result RestartResult
	err    error
}

// restartInBackground starts a restart and waits until it canceled the request.
func (f *restartFixture) restartInBackground(t *testing.T, ctx context.Context) <-chan restartOutcome {
	t.Helper()
	done := make(chan restartOutcome, 1)
	go func() {
		result, err := f.service.RestartOwnedRequest(ctx, RestartInput{RequestID: f.receipt.RequestID, Model: "provider/new"},
			WorkerOwner{OwnerID: restartOwner})
		done <- restartOutcome{result, err}
	}()
	pollCondition(t, func() bool {
		status, _ := f.service.Status(f.receipt.RequestID)
		return status.Status == canceling
	})
	return done
}

func pollCondition(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("condition never held")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func awaitRestart(t *testing.T, done <-chan restartOutcome) restartOutcome {
	t.Helper()
	select {
	case outcome := <-done:
		return outcome
	case <-time.After(20 * time.Second):
		t.Fatal("the restart never answered")
		return restartOutcome{}
	}
}

func TestRestartCancelsQueuedFollowUpsAndRefusesNewWorkUntilTheHandOverEnds(t *testing.T) {
	t.Parallel()
	f, release := startHeldRestartFixture(t)
	queued, err := f.service.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Follow up."}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}

	done := f.restartInBackground(t, context.Background())
	if _, err := f.service.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Another follow-up."}, Coordinator); err == nil ||
		!strings.Contains(err.Error(), "restart") {
		t.Fatalf("follow-up during the hand-over = %v, want a refusal", err)
	}
	if err := f.service.CloseWorker(context.Background(), f.receipt.WorkerID); !errors.Is(err, ErrWorkerCloseRefused) || !IsWorkerRestarting(err) {
		t.Fatalf("close during the hand-over = %v, want a refusal", err)
	}
	release()

	outcome := awaitRestart(t, done)
	if outcome.err != nil || len(outcome.result.CanceledQueuedRequestIDs) != 1 || outcome.result.CanceledQueuedRequestIDs[0] != queued.RequestID {
		t.Fatalf("restart = %+v, %v; want the queued follow-up named", outcome.result, outcome.err)
	}
	if status, _ := f.service.Status(queued.RequestID); status.Status != canceled {
		t.Fatalf("queued follow-up = %q, want canceled", status.Status)
	}
	if next := f.nextRun(t); !strings.Contains(next.task, "restarted with another model") {
		t.Fatalf("the backend ran %q instead of the restarted task", next.task)
	}
}

func TestRestartCompletesTheHandOverWhenTheCallerDisconnects(t *testing.T) {
	t.Parallel()
	f, release := startHeldRestartFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := f.restartInBackground(t, ctx)
	cancel()
	release()
	awaitRestart(t, done)

	pollCondition(t, func() bool {
		status, _ := f.service.Status(f.receipt.RequestID)
		return status.RestartedAs != nil && status.WorkerClosed
	})
}

func TestSecondConcurrentRestartIsRefused(t *testing.T) {
	t.Parallel()
	f, release := startHeldRestartFixture(t)
	done := f.restartInBackground(t, context.Background())

	_, err := f.restart("provider/other")
	if !errors.Is(err, ErrRestartRefused) {
		t.Fatalf("second restart = %v, want a refusal", err)
	}
	release()
	if outcome := awaitRestart(t, done); outcome.err != nil || outcome.result.WorkerID == "" {
		t.Fatalf("first restart = %+v, %v", outcome.result, outcome.err)
	}
}

func TestRestartWhoseNewWorkerCannotStartLeavesTheWorktreeWithTheOldWorker(t *testing.T) {
	t.Parallel()
	f, release := startHeldRestartFixture(t)
	tree := f.service.Snapshot().Workers[0].Worktree
	done := f.restartInBackground(t, context.Background())
	// The owner file cannot be handed over, so the new worker cannot start.
	owner := filepath.Join(tree.GitDir, worktreeOwnerFile)
	if err := os.Chmod(owner, 0400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(owner, 0600) })
	release()

	outcome := awaitRestart(t, done)
	if outcome.err != nil || outcome.result.WorkerID != "" || !strings.Contains(outcome.result.Message, "keeps its worktree") {
		t.Fatalf("restart = %+v, %v", outcome.result, outcome.err)
	}
	old, err := f.service.Status(f.receipt.RequestID)
	if err != nil || old.Status != canceled || old.RestartedAs != nil || old.WorkerClosed {
		t.Fatalf("old request = %q, restarted as %+v, closed %t, %v", old.Status, old.RestartedAs, old.WorkerClosed, err)
	}
	for _, listed := range f.service.Snapshot().Workers {
		if listed.ID == f.receipt.WorkerID && (listed.Worktree == nil || listed.Worktree.Path != tree.Path) {
			t.Fatalf("the old worker lost its worktree: %+v", listed.Worktree)
		}
	}
}

func TestRestartCopiesTheProfileAndItsCommitConvention(t *testing.T) {
	t.Parallel()
	f := startRestartFixture(t, writing)
	f.service.mu.Lock()
	run, _ := f.service.workerLocked(f.receipt.WorkerID)
	run.worker.Profile, run.worker.CommitConvention = "release", "Ticket NN: subject"
	f.service.mu.Unlock()

	result, err := f.restart("provider/new")
	if err != nil {
		t.Fatal(err)
	}
	f.service.mu.Lock()
	fresh, err := f.service.workerLocked(result.WorkerID)
	f.service.mu.Unlock()
	if err != nil || fresh.worker.Profile != "release" || fresh.worker.CommitConvention != "Ticket NN: subject" {
		t.Fatalf("new worker profile %q, convention %q, %v", fresh.worker.Profile, fresh.worker.CommitConvention, err)
	}
}

func TestArchiveCleanupAcceptsAWorktreeAHandOverAdopted(t *testing.T) {
	t.Parallel()
	f := startRestartFixture(t, writing)
	result, err := f.restart("provider/new")
	if err != nil {
		t.Fatal(err)
	}
	f.nextRun(t)
	if _, err := f.service.Wait(t.Context(), result.RequestID); err != nil {
		t.Fatal(err)
	}
	if err := f.service.CloseWorker(t.Context(), result.WorkerID); err != nil {
		t.Fatal(err)
	}

	if _, err := NewArchivedCleanup(f.service.stateDir, result.WorkerID).Preview(t.Context()); err != nil {
		t.Fatalf("archive cleanup of the adopted worktree = %v", err)
	}
}

// sessionStoreBackend records where it deletes stored sessions.
type sessionStoreBackend struct {
	restartBackend
	checkouts chan string
}

func (b sessionStoreBackend) DeleteStoredSessions(_ context.Context, _ worker.Descriptor, checkout string, _ []string) []string {
	b.checkouts <- checkout
	return nil
}

func TestStoredSessionsOfAWorkerThatHandedItsWorktreeOverAreNotDeletedInTheSourceCheckout(t *testing.T) {
	t.Parallel()
	service, err := NewService(t.Context(), t.TempDir(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	backend := sessionStoreBackend{checkouts: make(chan string, 1)}
	service.backends.Register(worker.Runtime(RuntimeOpenCode), backend)
	repository := initStartupTestRepository(t)

	service.deleteOwnedSessions(Worker{ID: "worker_old", Runtime: RuntimeOpenCode, Repository: repository, Role: writing,
		WorktreeHandedTo: "worker_new", NativeSessionID: "ses_1"}, nil)
	if checkout := <-backend.checkouts; checkout == repository {
		t.Fatalf("the deletion ran the runtime in the source checkout %s", checkout)
	}
}

// openingBackend opens a session at start once prepares is set, and its
// Open blocks until the startup ends, so a test can copy the state while a
// new worker owns its checkout but its runtime has not opened.
type openingBackend struct {
	restartBackend
	prepares *atomic.Bool
	opened   chan struct{}
}

func (b openingBackend) PreparesAtStart() bool { return b.prepares.Load() }

func (b openingBackend) Open(_ context.Context, startup context.Context, _ worker.Descriptor, _, _ string) (worker.Session, worker.OpenInfo, error) {
	b.opened <- struct{}{}
	<-startup.Done()
	return nil, worker.OpenInfo{}, startup.Err()
}

func TestCrashDuringARestartHandOverGivesTheWorktreeBackToTheOldWorker(t *testing.T) {
	t.Parallel()
	backend := openingBackend{restartBackend: restartBackend{runs: make(chan restartRun, 4)}, prepares: &atomic.Bool{}, opened: make(chan struct{}, 1)}
	f := startRestartFixtureWith(t, writing, backend.restartBackend)
	f.service.backends.Register(worker.Runtime(RuntimeOpenCode), backend)
	tree := f.service.Snapshot().Workers[0].Worktree
	backend.prepares.Store(true)
	go func() { _, _ = f.restart("provider/new") }()
	select {
	case <-backend.opened:
	case <-time.After(20 * time.Second):
		t.Fatal("the new worker's runtime never started to open")
	}

	// The service dies here: the new worker owns the checkout, its runtime
	// has not opened, and the old worker does not know of the hand-over.
	crashed := copyReviewRecords(t, f.service.stateDir)
	restored := restartService(t, crashed)
	restored.backends.Register(worker.Runtime(RuntimeOpenCode), restartBackend{runs: f.runs})

	owner, err := os.ReadFile(filepath.Join(tree.GitDir, worktreeOwnerFile))
	if err != nil || string(owner) != f.receipt.WorkerID {
		t.Fatalf("worktree owner after recovery = %q, %v, want the old worker %s", owner, err, f.receipt.WorkerID)
	}
	records, err := filepath.Glob(filepath.Join(crashed, "request_*.json"))
	if err != nil {
		t.Fatal(err)
	}
	var failedStart *historyRecord
	for _, path := range records {
		var record historyRecord
		data, err := os.ReadFile(path)
		if err == nil {
			err = json.Unmarshal(data, &record)
		}
		if err != nil {
			t.Fatal(err)
		}
		if record.Request.RestartOf == f.receipt.RequestID {
			record.Worker = readWorkerRecord(t, crashed, record.Request.RequestID)
			failedStart = &record
		}
	}
	if failedStart == nil || !failedStart.Worker.StartupFailed || failedStart.Worker.Worktree != nil ||
		failedStart.Worker.AdoptedFrom != f.receipt.WorkerID {
		t.Fatalf("recovered restart start = %+v, want a failed start without the handed-over worktree", failedStart)
	}

	followUp, err := restored.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Finish the feature.",
		WorkerOwner: WorkerOwner{OwnerID: restartOwner}}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case run := <-f.runs:
		if run.checkout != tree.Path {
			t.Fatalf("the follow-up ran in %s, want the old worker's worktree %s", run.checkout, tree.Path)
		}
	case <-time.After(10 * time.Second):
		status, err := restored.Status(followUp.RequestID)
		t.Fatalf("the old worker's follow-up never ran: %s %q, %v", status.Status, status.Error, err)
	}
}
