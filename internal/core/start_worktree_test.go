package core

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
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

// crashedStart is a writing start that stopped in the middle, as the next
// service finds it on disk.
type crashedStart struct {
	stateDir, repo, requestID string
	worker                    Worker
	// directory is <state>/worktrees/<worker>. It is the checkout itself, or
	// the closed directory around it.
	directory string
}

func newCrashedStart(t *testing.T) crashedStart {
	t.Helper()
	stateDir := t.TempDir()
	receipt, repo := startBlockedWritingWorker(t, stateDir)
	record := readWorkerRecord(t, stateDir, receipt.RequestID)
	c := crashedStart{stateDir: stateDir, repo: repo, requestID: receipt.RequestID, worker: record, directory: record.Worktree.Path}
	// Registered after the state directory, so it opens closed directories
	// before the test removes them.
	t.Cleanup(func() { _ = os.Chmod(c.directory, 0o700) })
	return c
}

// removeCheckout takes the checkout and its branch away, as if `git worktree
// add` never ran.
func (c crashedStart) removeCheckout(t *testing.T) {
	t.Helper()
	for _, args := range [][]string{
		{"worktree", "remove", c.worker.Worktree.Path},
		{"branch", "-D", c.worker.Worktree.Branch},
	} {
		if _, err := gitOutput(t.Context(), c.repo, args...); err != nil {
			t.Fatal(err)
		}
	}
}

// useClosedParent turns the crashed start into one of a Copilot writer, whose
// checkout lies in a closed directory of its own, and creates it again there.
func (c *crashedStart) useClosedParent(t *testing.T) {
	t.Helper()
	c.removeCheckout(t)
	service := &Service{requestState: newRequestState(c.stateDir)}
	tree, err := service.createWorktreeWithParent(t.Context(), c.repo, c.worker.ID, worktreeBase{}, true)
	if err != nil {
		t.Fatal(err)
	}
	c.worker.Worktree, c.worker.Runtime = tree, RuntimeCopilot
	editWorkerRecord(t, c.stateDir, c.requestID, func(w *Worker) { w.Worktree, w.Runtime = tree, RuntimeCopilot })
}

func (c crashedStart) openDirectory(t *testing.T) {
	t.Helper()
	if err := os.Chmod(c.directory, 0o700); err != nil {
		t.Fatal(err)
	}
}

func (c crashedStart) removeOwnerFile(t *testing.T) {
	t.Helper()
	if err := os.Remove(filepath.Join(c.worker.Worktree.GitDir, worktreeOwnerFile)); err != nil {
		t.Fatal(err)
	}
}

func (c crashedStart) chmodOwnerFile(t *testing.T, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(filepath.Join(c.worker.Worktree.GitDir, worktreeOwnerFile), mode); err != nil {
		t.Fatal(err)
	}
}

func rename(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

func TestRecoveryOfAnIncompleteStartRemovesOnlyAProvenCheckout(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		closed bool
		crash  func(t *testing.T, c crashedStart)
		// keeps says why recovery could not prove the directory and left it.
		keeps string
		// repair is set when the check itself could not run. It ends the
		// cause, after which the next start settles the directory.
		repair func(t *testing.T, c crashedStart)
		// keepsBranch and keepsDirectory describe what is left afterwards.
		keepsBranch, keepsDirectory bool
	}{
		{name: "before the checkout, an empty directory", keeps: "no Git registration", keepsDirectory: true,
			crash: func(t *testing.T, c crashedStart) {
				c.removeCheckout(t)
				forgetWorktree(t, c.stateDir, c.requestID)
				if err := os.Mkdir(c.directory, 0o700); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "before the checkout, nothing created",
			crash: func(t *testing.T, c crashedStart) {
				c.removeCheckout(t)
				forgetWorktree(t, c.stateDir, c.requestID)
			}},
		{name: "after the checkout, without ownership file", keeps: "ownership record", keepsBranch: true, keepsDirectory: true,
			crash: func(t *testing.T, c crashedStart) {
				forgetWorktree(t, c.stateDir, c.requestID)
				c.removeOwnerFile(t)
			}},
		{name: "after the checkout, repository unavailable", keeps: "not a git repository", keepsBranch: true, keepsDirectory: true,
			crash: func(t *testing.T, c crashedStart) {
				forgetWorktree(t, c.stateDir, c.requestID)
				rename(t, c.worker.Worktree.GitDir, c.worker.Worktree.GitDir+".away")
			},
			repair: func(t *testing.T, c crashedStart) {
				rename(t, c.worker.Worktree.GitDir+".away", c.worker.Worktree.GitDir)
			}},
		{name: "after the checkout, ownership file unreadable", keeps: "permission denied", keepsBranch: true, keepsDirectory: true,
			crash: func(t *testing.T, c crashedStart) {
				forgetWorktree(t, c.stateDir, c.requestID)
				c.chmodOwnerFile(t, 0)
			},
			repair: func(t *testing.T, c crashedStart) { c.chmodOwnerFile(t, 0o600) }},
		{name: "after the checkout, before its record",
			crash: func(t *testing.T, c crashedStart) { forgetWorktree(t, c.stateDir, c.requestID) }},
		{name: "recorded checkout", crash: func(*testing.T, crashedStart) {}},
		{name: "recorded checkout is missing",
			crash: func(t *testing.T, c crashedStart) {
				if _, err := gitOutput(t.Context(), c.repo, "worktree", "remove", c.worker.Worktree.Path); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "closed directory, empty", closed: true, keeps: "no checkout", keepsDirectory: true,
			crash: func(t *testing.T, c crashedStart) {
				c.openDirectory(t)
				c.removeCheckout(t)
				forgetWorktree(t, c.stateDir, c.requestID)
				if err := os.Mkdir(c.directory, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
					t.Fatal(err)
				}
			}},
		{name: "closed directory, before the checkout", closed: true, keeps: "no Git registration", keepsDirectory: true,
			crash: func(t *testing.T, c crashedStart) {
				c.openDirectory(t)
				c.removeCheckout(t)
				forgetWorktree(t, c.stateDir, c.requestID)
				if err := os.MkdirAll(c.worker.Worktree.Path, 0o700); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "closed directory replaced by a link", closed: true, keeps: "not a directory", keepsDirectory: true,
			crash: func(t *testing.T, c crashedStart) {
				c.openDirectory(t)
				c.removeCheckout(t)
				forgetWorktree(t, c.stateDir, c.requestID)
				if err := os.RemoveAll(c.directory); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(t.TempDir(), c.directory); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "closed directory, checkout without ownership file", closed: true, keeps: "ownership record", keepsBranch: true, keepsDirectory: true,
			crash: func(t *testing.T, c crashedStart) {
				forgetWorktree(t, c.stateDir, c.requestID)
				c.removeOwnerFile(t)
			}},
		{name: "closed directory, checkout before its record", closed: true,
			crash: func(t *testing.T, c crashedStart) { forgetWorktree(t, c.stateDir, c.requestID) }},
		{name: "closed directory, recorded checkout", closed: true, crash: func(*testing.T, crashedStart) {}},
		// The record names the path, not the directory that lies there now, so
		// the branch goes and the empty directory stays.
		{name: "closed directory, recorded checkout is missing", closed: true, keepsDirectory: true,
			crash: func(t *testing.T, c crashedStart) {
				c.openDirectory(t)
				if _, err := gitOutput(t.Context(), c.repo, "worktree", "remove", c.worker.Worktree.Path); err != nil {
					t.Fatal(err)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newCrashedStart(t)
			if tc.closed {
				c.useClosedParent(t)
			}
			tc.crash(t, c)

			repository, err := filepath.EvalSymlinks(c.repo)
			if err != nil {
				t.Fatal(err)
			}

			check := func(t *testing.T, service *Service) string {
				t.Helper()
				if _, err := os.Lstat(c.directory); (err == nil) != tc.keepsDirectory {
					t.Fatalf("directory kept = %v, want %v (%v)", err == nil, tc.keepsDirectory, err)
				}
				if kept := branchExists(t, c.repo, c.worker.Worktree.Branch); kept != tc.keepsBranch {
					t.Fatalf("branch kept = %v, want %v", kept, tc.keepsBranch)
				}
				if record := readWorkerRecord(t, c.stateDir, c.requestID); record.WorktreeRemoved != (tc.keeps == "") {
					t.Fatalf("record says removed = %v: %+v", record.WorktreeRemoved, record)
				}
				status, err := service.Status(c.requestID)
				if err != nil {
					t.Fatal(err)
				}
				if tc.keeps == "" {
					if strings.Contains(status.Error, "roll back") {
						t.Fatalf("error of a complete rollback = %q", status.Error)
					}
					return status.Error
				}
				wants := []string{tc.keeps, filepath.Base(c.directory)}
				if tc.repair == nil {
					wants = append(wants, "git -C "+repository+" worktree list", "by hand")
				} else {
					wants = append(wants, "next start checks it again")
					if strings.Contains(status.Error, "before you remove it") {
						t.Fatalf("a check that could not run asks for a removal: %q", status.Error)
					}
				}
				for _, want := range wants {
					if !strings.Contains(status.Error, want) {
						t.Fatalf("error %q does not say %q", status.Error, want)
					}
				}
				return status.Error
			}

			first := check(t, restartService(t, c.stateDir))

			// Recovery runs again after every restart and keeps the same things.
			second := restartService(t, c.stateDir)
			if tc.keeps != "" {
				second.retireFailedStartCheckout(c.worker.ID)
			}
			if again := check(t, second); again != first {
				t.Fatalf("error after the second recovery = %q, before %q", again, first)
			}

			if tc.repair != nil {
				tc.repair(t, c)
				restartService(t, c.stateDir)
				waitUntil(t, "the repeated check", func() bool {
					_, err := os.Lstat(c.directory)
					return os.IsNotExist(err) && !branchExists(t, c.repo, c.worker.Worktree.Branch) &&
						readWorkerRecord(t, c.stateDir, c.requestID).WorktreeRemoved
				})
			}
		})
	}
}

// A check that the shutdown or its time limit cut off says nothing about the
// directory, so it must not ask the user to remove it.
func TestCutOffCheckOfALeftoverIsLeftToTheNextStart(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	service, err := NewService(ctx, t.TempDir(), "", "")
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	service.WaitForShutdown()
	root, err := service.worktreeRoot()
	if err != nil {
		t.Fatal(err)
	}
	record := Worker{ID: "worker_crashed", Role: writing, Runtime: RuntimeCodex, Repository: initStartupTestRepository(t)}
	directory := filepath.Join(root, record.ID)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	// With a registration in place, only Git can say whose checkout this is.
	if err := os.WriteFile(filepath.Join(directory, ".git"), []byte("gitdir: elsewhere\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	err = service.rollBackStart(&record)

	if err == nil || !strings.Contains(err.Error(), "next start checks it again") || strings.Contains(err.Error(), "before you remove it") {
		t.Errorf("rollback with a cut-off check = %v; want it left to the next start", err)
	}
	if record.WorktreeRemoved {
		t.Errorf("the record claims an unchecked directory is gone")
	}
}

// Without a worktree record, the expected name is all that ties an empty
// directory to the worker.
func TestReconcileKeepsAnEmptyDirectoryThatNoWorktreeRecordNames(t *testing.T) {
	t.Parallel()
	service := restartService(t, t.TempDir())
	root, err := service.worktreeRoot()
	if err != nil {
		t.Fatal(err)
	}
	record := Worker{ID: "worker_crashed", Role: writing, Runtime: RuntimeCopilot}
	directory := filepath.Join(root, record.ID)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}

	err = service.reconcileWorktreeParent(record)

	if err == nil || !strings.Contains(err.Error(), directory) {
		t.Errorf("reconcile = %v; want it to name the directory it keeps", err)
	}
	if info, err := os.Stat(directory); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the directory = %v, %v; want it untouched", info, err)
	}
}

func forgetWorktree(t *testing.T, stateDir, requestID string) {
	t.Helper()
	editWorkerRecord(t, stateDir, requestID, func(w *Worker) { w.Worktree = nil })
}

func editWorkerRecord(t *testing.T, stateDir, requestID string, edit func(*Worker)) {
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
	edit(&record.Worker)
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
