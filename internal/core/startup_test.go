package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/opencode"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type startupTestBackend struct {
	entered chan struct{}
	err     error
}

func (startupTestBackend) PreparesAtStart() bool { return true }

func (b startupTestBackend) Open(_ context.Context, startup context.Context, _ worker.Descriptor, _, _ string) (worker.Session, worker.OpenInfo, error) {
	if b.entered != nil {
		close(b.entered)
		<-startup.Done()
		return nil, worker.OpenInfo{}, startup.Err()
	}

	return nil, worker.OpenInfo{}, b.err
}

func (startupTestBackend) Run(worker.Session, worker.Request) (worker.Session, string, error) {
	return nil, "", errors.New("the startup fixture must not run a request")
}

type openCodeStartupFixture struct {
	startupTestBackend
	worker.Describer
	worker.StartModelValidator
	worker.ProviderSignIn
	worker.ModelCheckSupport
}

func newStartupTestService(t *testing.T, stateDir string, backend startupTestBackend) *Service {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	service, err := NewService(ctx, stateDir, "", "")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	policy := opencode.Backend{}
	service.backends.Register(worker.OpenCode, openCodeStartupFixture{
		startupTestBackend:  backend,
		Describer:           policy,
		StartModelValidator: policy,
		ProviderSignIn:      policy,
		ModelCheckSupport:   policy,
	})
	t.Cleanup(func() {
		cancel()
		service.WaitForShutdown()
	})

	return service
}

func waitForStartupBackend(t *testing.T, service *Service, requestID string, entered <-chan struct{}) {
	t.Helper()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(30 * time.Second)
	for {
		select {
		case <-entered:
			return
		case <-tick.C:
			status, err := service.Status(requestID)
			if err != nil {
				t.Fatal(err)
			}
			if status.finished() {
				t.Fatalf("request %s ended before backend startup (%s): %s", requestID, status.Status, status.Error)
			}
		case <-deadline:
			t.Fatalf("timed out waiting for backend startup for request %s", requestID)
		}
	}
}

func initStartupTestRepository(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false",
			"commit", "-qm", "Initial checkout", "--allow-empty"},
	} {
		if _, err := gitOutput(t.Context(), repo, args...); err != nil {
			t.Fatal(err)
		}
	}

	return repo
}

func TestStartReturnsDurableReceiptBeforeBackendAndCanBeCanceled(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	backend := startupTestBackend{entered: make(chan struct{})}
	service := newStartupTestService(t, stateDir, backend)
	input := StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, SubmissionID: "startup", Task: "Test startup"}

	receipt, err := service.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	<-backend.entered

	if closed, err := ReadClosedWorkers(stateDir); err != nil || len(closed) != 0 {
		t.Fatalf("closed workers after a failed start = %+v, %v", closed, err)
	}
	if archive, err := ReadArchive(stateDir); err != nil || len(archive) != 0 {
		t.Fatalf("archive showed a pending start: %+v, %v", archive, err)
	}

	restartedDir := copyReviewRecords(t, stateDir)
	restarted := newStartupTestService(t, restartedDir, startupTestBackend{})
	if status, err := restarted.Status(receipt.RequestID); err != nil || status.Status != interrupted {
		t.Fatalf("interrupted startup status = %+v, %v", status, err)
	}
	if replay, err := restarted.Start(input); err != nil || !reflect.DeepEqual(replay, receipt) {
		t.Fatalf("startup replay = %+v, %v, want %+v", replay, err, receipt)
	}

	canceledStart, err := service.Cancel(receipt.WorkerID, CancelOptions{})
	if err != nil || !slices.Equal(canceledStart.RequestIDs, []string{receipt.RequestID}) {
		t.Fatalf("cancel returned %+v, %v", canceledStart, err)
	}
	if outcome, err := service.Wait(t.Context(), receipt.RequestID); err != nil || outcome.Status != canceled {
		t.Fatalf("canceled startup outcome = %+v, %v", outcome, err)
	}
}

func TestStartRejectsAnUnrecordableReceipt(t *testing.T) {
	t.Parallel()
	stateDir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	backend := startupTestBackend{entered: make(chan struct{})}
	service := newStartupTestService(t, stateDir, backend)
	if err := os.Rename(stateDir, stateDir+"-offline"); err != nil {
		t.Fatal(err)
	}

	input := StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Task: "Test admission"}
	if receipt, err := service.Start(input); err == nil || !reflect.DeepEqual(receipt, Receipt{}) {
		t.Fatalf("unrecordable start accepted: %+v, %v", receipt, err)
	}
	select {
	case <-backend.entered:
		t.Fatal("an unrecordable start ran the backend")
	default:
	}
}

func TestFailedStartReleasesItsSourceWorktree(t *testing.T) {
	t.Parallel()
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{err: errors.New("startup fixture rejected the model")})
	tree, err := service.createWorktree(t.Context(), initStartupTestRepository(t), "source-worker", worktreeBase{})
	if err != nil {
		t.Fatal(err)
	}

	receipt, err := service.Start(StartInput{Repository: tree.Path, Runtime: RuntimeOpenCode, Task: "Review the linked worktree"})
	if err != nil {
		t.Fatal(err)
	}
	if outcome, err := service.Wait(t.Context(), receipt.RequestID); err != nil || outcome.Status != failed {
		t.Fatalf("startup outcome = %+v, %v", outcome, err)
	}

	lock, err := lockWorktreeForCleanup(tree, 0)
	if err != nil {
		t.Fatalf("failed startup kept the source locked: %v", err)
	}
	lock.Close()
}

func TestStartReplaysAfterCheckoutMovesAndAcceptsHistoricalSymlinkReceipts(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	backend := startupTestBackend{err: errors.New("startup fixture rejected the model")}
	service := newStartupTestService(t, stateDir, backend)
	repo := initStartupTestRepository(t)
	link := filepath.Join(t.TempDir(), "checkout")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}

	input := StartInput{Repository: link, Runtime: RuntimeOpenCode, Task: "Review via symlink", SubmissionID: "linked"}
	receipt, err := service.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Wait(t.Context(), receipt.RequestID); err != nil {
		t.Fatal(err)
	}

	recordPath := filepath.Join(stateDir, receipt.RequestID+".json")
	data, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	var record requestRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	record.Request.Runtime = ""
	writeArchiveFixture(t, recordPath, record)

	restarted := newStartupTestService(t, stateDir, backend)
	if replay, err := restarted.Start(input); err != nil || !reflect.DeepEqual(replay, receipt) {
		t.Fatalf("historical symlink replay = %+v, %v, want %+v", replay, err, receipt)
	}
	if err := os.Rename(repo, filepath.Join(t.TempDir(), "moved")); err != nil {
		t.Fatal(err)
	}
	if replay, err := restarted.Start(input); err != nil || !reflect.DeepEqual(replay, receipt) {
		t.Fatalf("replay after checkout moved = %+v, %v, want %+v", replay, err, receipt)
	}
}

func TestClosingAStartingWriterDoesNotReportItsRolledBackWorktree(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	backend := startupTestBackend{entered: make(chan struct{})}
	service := newStartupTestService(t, stateDir, backend)
	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Role: writing, Task: "Write"})
	if err != nil {
		t.Fatal(err)
	}
	<-backend.entered
	tree := service.List().Workers[0].Worktree
	if tree == nil {
		t.Fatal("the starting writer has no worktree")
	}

	result, err := service.CloseWorkerResult(t.Context(), receipt.WorkerID, false)

	if err != nil || result.WorktreeKept != "" {
		t.Fatalf("close = %+v, %v, want no kept worktree", result, err)
	}
	if _, err := os.Stat(tree.Path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the worktree of the closed start stayed: %v", err)
	}
	if workers := service.List().Workers; len(workers) != 0 {
		t.Errorf("workers = %+v, want none", workers)
	}
}

func TestSubmitExplainsAClosedStartOnlyToItsOwner(t *testing.T) {
	t.Parallel()
	for _, owner := range []string{"owner", ""} {
		t.Run("owner="+owner, func(t *testing.T) {
			state := t.TempDir()
			backend := startupTestBackend{entered: make(chan struct{})}
			s := newStartupTestService(t, state, backend)
			repo := initStartupTestRepository(t)
			start, err := s.Start(StartInput{Repository: repo, Runtime: RuntimeOpenCode, Role: writing,
				WorkerOwner: WorkerOwner{OwnerID: owner}, Task: "Write"})
			if err != nil {
				t.Fatal(err)
			}
			waitForStartupBackend(t, s, start.RequestID, backend.entered)
			tree := s.List().Workers[0].Worktree
			if err := s.CloseWorker(t.Context(), start.WorkerID); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(tree.Path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("worktree after rollback: %v", err)
			}
			// Even a new branch at the same name is no safe base.
			if _, err := gitOutput(t.Context(), repo, "branch", tree.Branch); err != nil {
				t.Fatalf("reuse the rolled-back branch name: %v", err)
			}
			for _, service := range []*Service{s, newStartupTestService(t, state, startupTestBackend{})} {
				for _, caller := range []string{"owner", "other", ""} {
					input := SubmitInput{WorkerID: start.WorkerID, Task: "Continue", WorkerOwner: WorkerOwner{OwnerID: caller}}
					got, err := service.Submit(input, Coordinator)
					if !reflect.DeepEqual(got, Receipt{}) {
						t.Fatalf("unexpected receipt: %+v", got)
					}
					if caller == "" || caller != owner {
						if err != ErrWorkerNotFound {
							t.Errorf("caller %q learned about the start: %v", caller, err)
						}
						continue
					}
					if !errors.Is(err, errWorkerClosed) || !strings.Contains(err.Error(), "closed during startup") ||
						!strings.Contains(err.Error(), "start a new writing worker") || strings.Contains(err.Error(), tree.Path) ||
						strings.Contains(err.Error(), tree.Branch) {
						t.Errorf("owner's refusal after rollback: %v", err)
					}
				}
			}
		})
	}
}
