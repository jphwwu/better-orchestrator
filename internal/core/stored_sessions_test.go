package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// storedSessionBackend creates one stored session per open and records
// which sessions its live sessions and its storage remove.
type storedSessionBackend struct {
	mu        sync.Mutex
	opened    chan struct{}
	release   chan struct{}
	failLive  bool
	removed   []string
	reachedBy []string
	nextID    int

	// removing, when set, is closed as a storage removal begins, which then
	// waits for releaseRemoval.
	removing       chan struct{}
	releaseRemoval chan struct{}
}

func (b *storedSessionBackend) PreparesAtStart() bool { return true }

func (b *storedSessionBackend) Open(ctx, startup context.Context, d worker.Descriptor, _, _ string) (worker.Session, worker.OpenInfo, error) {
	b.mu.Lock()
	b.nextID++
	id := "stored-session-" + string(rune('0'+b.nextID))
	b.mu.Unlock()

	if err := d.RecordSession(id); err != nil {
		return nil, worker.OpenInfo{}, err
	}
	if b.opened != nil {
		close(b.opened)
		select {
		case <-b.release:
		case <-startup.Done():
		}
	}

	return &storedTestSession{backend: b, context: ctx}, worker.OpenInfo{SessionID: id}, nil
}

// Run reopens a session the request loop does not hold, the way OpenCode
// does for a follow-up after a restart.
func (b *storedSessionBackend) Run(session worker.Session, req worker.Request) (worker.Session, string, error) {
	if session == nil {
		opened, _, err := worker.OpenDuringRequest(b, req)
		if err != nil {
			return nil, "", err
		}
		session = opened
	}

	return session, "done", nil
}

func (b *storedSessionBackend) DeleteStoredSessions(ctx context.Context, _ worker.Descriptor, _ string, ids []string) []string {
	if b.removing != nil {
		close(b.removing)
		select {
		case <-b.releaseRemoval:
		case <-ctx.Done():
			return ids
		}
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	b.removed = append(b.removed, ids...)
	b.reachedBy = append(b.reachedBy, "storage")
	return nil
}

func (b *storedSessionBackend) removals() ([]string, []string) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return slices.Clone(b.removed), slices.Clone(b.reachedBy)
}

type storedTestSession struct {
	backend *storedSessionBackend
	context context.Context
}

func (s *storedTestSession) Close()                         {}
func (s *storedTestSession) Reusable() bool                 { return true }
func (s *storedTestSession) StopBackgroundTerminals() error { return nil }
func (s *storedTestSession) WaitForWork(wake <-chan struct{}) bool {
	select {
	case <-wake:
		return true
	case <-s.context.Done():
		return false
	}
}

func (s *storedTestSession) DeleteStoredSessions(_ context.Context, ids []string) []string {
	b := s.backend
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.failLive {
		return ids
	}
	b.removed = append(b.removed, ids...)
	b.reachedBy = append(b.reachedBy, "live session")
	return nil
}

// newStoredSessionService registers the backend before restore, so the
// removal of leftover sessions after a restart reaches it.
func newStoredSessionService(t *testing.T, stateDir string, backend *storedSessionBackend) *Service {
	t.Helper()
	previous := newBackends
	newBackends = func(*Service) *worker.Registry {
		registry := worker.NewRegistry()
		registry.Register(worker.OpenCode, backend)
		return registry
	}
	defer func() { newBackends = previous }()

	ctx, cancel := context.WithCancel(t.Context())
	service, err := NewService(ctx, stateDir, "", "")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		service.WaitForShutdown()
	})

	return service
}

func readWorkerRecord(t *testing.T, stateDir, requestID string) Worker {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(stateDir, requestID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var record historyRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}

	return record.Worker
}

func TestStartCanceledRightAfterOpenRemovesItsStoredSession(t *testing.T) {
	stateDir := t.TempDir()
	backend := &storedSessionBackend{opened: make(chan struct{}), release: make(chan struct{})}
	service := newStoredSessionService(t, stateDir, backend)

	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Task: "Cancel after open"})
	if err != nil {
		t.Fatal(err)
	}
	<-backend.opened
	if owned := readWorkerRecord(t, stateDir, receipt.RequestID); owned.NativeSessionID != "stored-session-1" || !owned.StartupPending {
		t.Fatalf("the created session was not recorded as owned before the start continued: %+v", owned)
	}

	if _, err := service.Cancel(receipt.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	if outcome, err := service.Wait(t.Context(), receipt.RequestID); err != nil || outcome.Status != canceled {
		t.Fatalf("canceled start = %+v, %v", outcome, err)
	}

	removed, reachedBy := backend.removals()
	if !slices.Equal(removed, []string{"stored-session-1"}) || !slices.Equal(reachedBy, []string{"live session"}) {
		t.Fatalf("removed %v through %v", removed, reachedBy)
	}
	if failedStart := readWorkerRecord(t, stateDir, receipt.RequestID); len(failedStart.ownedSessions()) != 0 {
		t.Fatalf("the failed start still owns removed sessions: %+v", failedStart)
	}
}

func TestStoredSessionsLeftByAnInterruptedStartAreRemovedAfterRestart(t *testing.T) {
	stateDir := t.TempDir()
	backend := &storedSessionBackend{opened: make(chan struct{}), release: make(chan struct{})}
	service := newStoredSessionService(t, stateDir, backend)

	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Task: "Crash after open"})
	if err != nil {
		t.Fatal(err)
	}
	<-backend.opened

	// A crash right after the backend created its session leaves only the
	// pending record behind.
	restartedDir := t.TempDir()
	record, err := os.ReadFile(filepath.Join(stateDir, receipt.RequestID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(restartedDir, receipt.RequestID+".json"), record, 0600); err != nil {
		t.Fatal(err)
	}

	storage := &storedSessionBackend{}
	restarted := newStoredSessionService(t, restartedDir, storage)
	if status, err := restarted.Status(receipt.RequestID); err != nil || status.Status != interrupted {
		t.Fatalf("interrupted start = %+v, %v", status, err)
	}
	waitForStoredSessionRemoval(t, storage, restartedDir, receipt.RequestID, []string{"stored-session-1"})
}

func TestStoredSessionsKeptAfterAFailedRemovalAreRetriedAfterRestart(t *testing.T) {
	stateDir := t.TempDir()
	backend := &storedSessionBackend{opened: make(chan struct{}), release: make(chan struct{}), failLive: true}
	service := newStoredSessionService(t, stateDir, backend)

	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Task: "Cancel with busy storage"})
	if err != nil {
		t.Fatal(err)
	}
	<-backend.opened
	if _, err := service.Cancel(receipt.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Wait(t.Context(), receipt.RequestID); err != nil {
		t.Fatal(err)
	}
	if failedStart := readWorkerRecord(t, stateDir, receipt.RequestID); failedStart.NativeSessionID != "stored-session-1" {
		t.Fatalf("the failed start dropped a session it could not remove: %+v", failedStart)
	}

	storage := &storedSessionBackend{}
	newStoredSessionService(t, stateDir, storage)
	waitForStoredSessionRemoval(t, storage, stateDir, receipt.RequestID, []string{"stored-session-1"})
}

func TestClosingAWorkerRemovesItsStoredSessions(t *testing.T) {
	stateDir := t.TempDir()
	backend := &storedSessionBackend{}
	service := newStoredSessionService(t, stateDir, backend)

	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Task: "Review and close"})
	if err != nil {
		t.Fatal(err)
	}
	if outcome, err := service.Wait(t.Context(), receipt.RequestID); err != nil || outcome.Status != completed {
		t.Fatalf("start = %+v, %v", outcome, err)
	}
	if removed, _ := backend.removals(); len(removed) != 0 {
		t.Fatalf("an open worker lost its stored session: %v", removed)
	}

	if err := service.CloseWorker(t.Context(), receipt.WorkerID); err != nil {
		t.Fatal(err)
	}
	removed, reachedBy := backend.removals()
	if !slices.Equal(removed, []string{"stored-session-1"}) || !slices.Equal(reachedBy, []string{"live session"}) {
		t.Fatalf("removed %v through %v", removed, reachedBy)
	}
	if closed := readWorkerRecord(t, stateDir, receipt.RequestID); len(closed.ownedSessions()) != 0 || !closed.Closed {
		t.Fatalf("the closed worker still owns removed sessions: %+v", closed)
	}
}

func TestClosingARestoredWorkerRemovesItsStoredSessionsWithoutALiveSession(t *testing.T) {
	stateDir := t.TempDir()
	service := newStoredSessionService(t, stateDir, &storedSessionBackend{})
	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Task: "Review before restart"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Wait(t.Context(), receipt.RequestID); err != nil {
		t.Fatal(err)
	}

	// The restarted service has no live session for the open worker.
	restartedDir := t.TempDir()
	record, err := os.ReadFile(filepath.Join(stateDir, receipt.RequestID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(restartedDir, receipt.RequestID+".json"), record, 0600); err != nil {
		t.Fatal(err)
	}

	storage := &storedSessionBackend{}
	restarted := newStoredSessionService(t, restartedDir, storage)
	if removed, _ := storage.removals(); len(removed) != 0 {
		t.Fatalf("restoring an open worker removed its resumable session: %v", removed)
	}
	if err := restarted.CloseWorker(t.Context(), receipt.WorkerID); err != nil {
		t.Fatal(err)
	}
	waitForStoredSessionRemoval(t, storage, restartedDir, receipt.RequestID, []string{"stored-session-1"})
	if _, reachedBy := storage.removals(); !slices.Equal(reachedBy, []string{"storage"}) {
		t.Fatalf("removed through %v", reachedBy)
	}
}

func TestClosingARestoredWorkerReturnsBeforeItsStoredSessionsAreRemoved(t *testing.T) {
	stateDir := t.TempDir()
	service := newStoredSessionService(t, stateDir, &storedSessionBackend{})
	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Task: "Review before restart"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Wait(t.Context(), receipt.RequestID); err != nil {
		t.Fatal(err)
	}

	restartedDir := t.TempDir()
	record, err := os.ReadFile(filepath.Join(stateDir, receipt.RequestID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(restartedDir, receipt.RequestID+".json"), record, 0600); err != nil {
		t.Fatal(err)
	}

	// The storage removal blocks until the test releases it.
	storage := &storedSessionBackend{removing: make(chan struct{}), releaseRemoval: make(chan struct{})}
	restarted := newStoredSessionService(t, restartedDir, storage)
	closed := make(chan error, 1)
	go func() { closed <- restarted.CloseWorker(t.Context(), receipt.WorkerID) }()
	<-storage.removing
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("closing the worker waited for the removal of its stored sessions")
	}
	if owned := readWorkerRecord(t, restartedDir, receipt.RequestID); !owned.Closed || owned.NativeSessionID != "stored-session-1" {
		t.Fatalf("the closed worker dropped a session before its removal: %+v", owned)
	}

	close(storage.releaseRemoval)
	waitForStoredSessionRemoval(t, storage, restartedDir, receipt.RequestID, []string{"stored-session-1"})
}

func waitForStoredSessionRemoval(t *testing.T, storage *storedSessionBackend, stateDir, requestID string, want []string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		removed, _ := storage.removals()
		owned := readWorkerRecord(t, stateDir, requestID).ownedSessions()
		if slices.Equal(removed, want) && len(owned) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("removed %v, still owned %v, want %v removed", removed, owned, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestFollowUpRecordsAReopenedStoredSessionBeforeRetiringTheOldOne(t *testing.T) {
	stateDir := t.TempDir()
	service := newStoredSessionService(t, stateDir, &storedSessionBackend{})
	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Task: "Review before restart"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Wait(t.Context(), receipt.RequestID); err != nil {
		t.Fatal(err)
	}

	restartedDir := t.TempDir()
	record, err := os.ReadFile(filepath.Join(stateDir, receipt.RequestID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(restartedDir, receipt.RequestID+".json"), record, 0600); err != nil {
		t.Fatal(err)
	}

	// The restarted service has no live session, so the follow-up reopens one.
	storage := &storedSessionBackend{nextID: 1, opened: make(chan struct{}), release: make(chan struct{})}
	restarted := newStoredSessionService(t, restartedDir, storage)
	followUp, err := restarted.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Continue"}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	<-storage.opened

	// A crash at this point must leave both sessions on record. Until the
	// backend reports whether the session to resume is gone, it stays the
	// worker's and the new one is owned for removal.
	pending := readWorkerRecord(t, restartedDir, followUp.RequestID)
	if pending.NativeSessionID != "stored-session-1" || !slices.Equal(pending.AbandonedSessionIDs, []string{"stored-session-2"}) {
		t.Fatalf("the reopened session was not recorded as owned right after its creation: %+v", pending)
	}

	close(storage.release)
	if outcome, err := restarted.Wait(t.Context(), followUp.RequestID); err != nil || outcome.Status != completed {
		t.Fatalf("follow-up = %+v, %v", outcome, err)
	}
}
