package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// startBlockedWritingWorker leaves a writing worker's start pending in its own
// service, with the worktree created and recorded, and returns what a restart
// would find.
func startBlockedWritingWorker(t *testing.T, stateDir string) (Receipt, string) {
	t.Helper()
	repo := initStartupTestRepository(t)
	entered := make(chan struct{})
	service := newStartupTestService(t, stateDir, startupTestBackend{entered: entered})
	receipt, err := service.Start(StartInput{Repository: repo, Runtime: RuntimeOpenCode, Role: writing, Task: "Write"})
	if err != nil {
		t.Fatal(err)
	}
	<-entered

	return receipt, repo
}

func restartService(t *testing.T, stateDir string) *Service {
	t.Helper()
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

func branchExists(t *testing.T, repo, branch string) bool {
	t.Helper()
	_, err := gitOutput(t.Context(), repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	return err == nil
}

func waitUntil(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestInterruptedWritingStartRollsBackItsRecordedWorktree(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	receipt, repo := startBlockedWritingWorker(t, stateDir)
	record := readWorkerRecord(t, stateDir, receipt.RequestID)
	if record.Worktree == nil {
		t.Fatalf("the pending start did not record its checkout: %+v", record)
	}
	path, branch := record.Worktree.Path, record.Worktree.Branch

	restartService(t, stateDir)

	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("the interrupted start kept its checkout: %v", err)
	}
	if branchExists(t, repo, branch) {
		t.Fatalf("the interrupted start kept its branch %s", branch)
	}
	if after := readWorkerRecord(t, stateDir, receipt.RequestID); !after.WorktreeRemoved || !after.StartupFailed || after.StartupPending {
		t.Fatalf("restored record = %+v", after)
	}
}

func TestInterruptedWritingStartKeepsAChangedWorktreeAndRetriesAfterRestart(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	receipt, repo := startBlockedWritingWorker(t, stateDir)
	record := readWorkerRecord(t, stateDir, receipt.RequestID)
	path, branch := record.Worktree.Path, record.Worktree.Branch
	changed := filepath.Join(path, "notes.txt")
	if err := os.WriteFile(changed, []byte("work in progress"), 0600); err != nil {
		t.Fatal(err)
	}

	first := restartService(t, stateDir)
	if _, err := os.Lstat(changed); err != nil {
		t.Fatalf("a checkout with changes was removed: %v", err)
	}
	if after := readWorkerRecord(t, stateDir, receipt.RequestID); after.WorktreeRemoved {
		t.Fatalf("the record claims a checkout with changes is gone: %+v", after)
	}
	status, err := first.Status(receipt.RequestID)
	if err != nil || status.Worktree == nil {
		t.Fatalf("status = %+v, %v", status, err)
	}

	// Once the changes are gone, the next restart finishes the removal.
	if err := os.Remove(changed); err != nil {
		t.Fatal(err)
	}
	restartService(t, stateDir)
	waitUntil(t, "the retried rollback", func() bool {
		_, err := os.Lstat(path)
		return os.IsNotExist(err) && !branchExists(t, repo, branch) && readWorkerRecord(t, stateDir, receipt.RequestID).WorktreeRemoved
	})
}

func TestStartThatCrashedBeforeRecordingItsWorktreeRemovesTheLeftover(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	receipt, repo := startBlockedWritingWorker(t, stateDir)
	record := readWorkerRecord(t, stateDir, receipt.RequestID)
	path, branch := record.Worktree.Path, record.Worktree.Branch

	// The crash came after `git worktree add` and before the record.
	forgetWorktree(t, stateDir, receipt.RequestID)

	restartService(t, stateDir)

	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("the leftover checkout stayed: %v", err)
	}
	if branchExists(t, repo, branch) {
		t.Fatalf("the leftover branch %s stayed", branch)
	}
}

func TestStartThatCrashedBeforeRecordingItsWorktreeKeepsAForeignDirectory(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	receipt, _ := startBlockedWritingWorker(t, stateDir)
	record := readWorkerRecord(t, stateDir, receipt.RequestID)
	path := record.Worktree.Path
	forgetWorktree(t, stateDir, receipt.RequestID)

	// Without its ownership file the checkout is not provably ours.
	if err := os.Remove(filepath.Join(record.Worktree.GitDir, worktreeOwnerFile)); err != nil {
		t.Fatal(err)
	}
	restartService(t, stateDir)

	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("a checkout without an ownership record was removed: %v", err)
	}
}

func TestStartThatCrashedBeforeRecordingItsWorktreeKeepsABranchWithItsOwnCommits(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	receipt, repo := startBlockedWritingWorker(t, stateDir)
	record := readWorkerRecord(t, stateDir, receipt.RequestID)
	path, branch := record.Worktree.Path, record.Worktree.Branch
	if _, err := gitOutput(t.Context(), path, "-c", "user.name=Test", "-c", "user.email=test@example.com",
		"commit", "--allow-empty", "-m", "Work in the leftover checkout"); err != nil {
		t.Fatal(err)
	}
	forgetWorktree(t, stateDir, receipt.RequestID)

	restartService(t, stateDir)

	if !branchExists(t, repo, branch) {
		t.Fatalf("the leftover branch %s with its own commit was deleted", branch)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("the leftover checkout with its own commit was removed: %v", err)
	}
	if after := readWorkerRecord(t, stateDir, receipt.RequestID); after.WorktreeRemoved {
		t.Fatalf("the record claims the kept checkout is gone: %+v", after)
	}
}

func TestRemovedCheckoutWhoseBranchStayedDeletesTheBranchAfterRestart(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	receipt, repo := startBlockedWritingWorker(t, stateDir)
	record := readWorkerRecord(t, stateDir, receipt.RequestID)
	path, branch := record.Worktree.Path, record.Worktree.Branch

	// `git worktree remove` succeeded, then deleting the branch failed.
	if _, err := gitOutput(t.Context(), repo, "worktree", "remove", path); err != nil {
		t.Fatal(err)
	}

	restartService(t, stateDir)

	if branchExists(t, repo, branch) {
		t.Fatalf("the branch %s of the removed checkout stayed", branch)
	}
	if after := readWorkerRecord(t, stateDir, receipt.RequestID); !after.WorktreeRemoved {
		t.Fatalf("the record keeps a removed checkout: %+v", after)
	}
}

func TestStartThatLeftNoCheckoutIsRecordedAsRemoved(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	receipt, repo := startBlockedWritingWorker(t, stateDir)
	record := readWorkerRecord(t, stateDir, receipt.RequestID)
	if _, err := gitOutput(t.Context(), repo, "worktree", "remove", record.Worktree.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := gitOutput(t.Context(), repo, "branch", "-D", record.Worktree.Branch); err != nil {
		t.Fatal(err)
	}
	forgetWorktree(t, stateDir, receipt.RequestID)

	restartService(t, stateDir)

	if after := readWorkerRecord(t, stateDir, receipt.RequestID); !after.WorktreeRemoved || after.Worktree != nil {
		t.Fatalf("a start without a checkout is scanned again after every restart: %+v", after)
	}
}

func forgetWorktree(t *testing.T, stateDir, requestID string) {
	t.Helper()
	file := filepath.Join(stateDir, workerFilename(readWorkerRecord(t, stateDir, requestID).ID))
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var record workerRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	record.Worker.Worktree = nil
	if data, err = json.Marshal(record); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
}

// reopeningBackend spends its session after each request, so the next request
// reopens one that verifies a different provider.
type reopeningBackend struct{ startupTestBackend }

func (reopeningBackend) Open(context.Context, context.Context, worker.Descriptor, string, string) (worker.Session, worker.OpenInfo, error) {
	return nil, worker.OpenInfo{Provider: "start-provider"}, nil
}

func (reopeningBackend) Run(session worker.Session, req worker.Request) (worker.Session, string, error) {
	if session == nil {
		req.ObserveProvider("reopened-provider", "reopened-model")
	}

	return nil, "done", nil
}

func TestReopenedSessionRefreshesTheWorkersProviderAndModel(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	service := newStartupTestService(t, stateDir, startupTestBackend{})
	service.backends.Register(worker.OpenCode, reopeningBackend{})

	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Task: "First"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Wait(t.Context(), receipt.RequestID); err != nil {
		t.Fatal(err)
	}

	second, err := service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Second"}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Wait(t.Context(), second.RequestID); err != nil {
		t.Fatal(err)
	}
	status, err := service.Status(second.RequestID)
	if err != nil || status.Provider != "reopened-provider" || status.EffectiveModel != "reopened-model" {
		t.Fatalf("status after reopen = %+v, %v", status, err)
	}
}
