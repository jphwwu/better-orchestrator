package core

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

var closeTestIdentity = []string{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false"}

// startFinishedWriter starts a writer in repo, whose backend runs work in its
// checkout, and waits until the request has completed.
func startFinishedWriter(t *testing.T, repo string, work func(t *testing.T, checkout string)) (*Service, Worker) {
	t.Helper()
	service, worker, _ := startFinishedWriterIn(t, t.TempDir(), repo, work)
	return service, worker
}

// startFinishedWriterIn is startFinishedWriter on stateDir; it also returns the
// function that shuts the service down.
func startFinishedWriterIn(t *testing.T, stateDir, repo string, work func(t *testing.T, checkout string)) (*Service, Worker, func()) {
	t.Helper()
	service, shutdown := newRejectingServiceIn(t, stateDir, &rejectingBackend{rejectFrom: 99, work: func(checkout string) {
		if work != nil {
			work(t, checkout)
		}
	}})
	receipt, err := service.Start(StartInput{
		Repository: repo, Runtime: RuntimeOpenCode, Role: writing,
		Model: "github-copilot/gpt-5.6-luna", Task: "Implement the change",
	})
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := service.Wait(t.Context(), receipt.RequestID)
	if err != nil || outcome.Status != completed {
		t.Fatalf("request = %+v, %v", outcome, err)
	}

	return service, onlyWorker(t, service), shutdown
}

func closeGit(t *testing.T, checkout string, args ...string) string {
	t.Helper()
	output, err := gitOutput(t.Context(), checkout, append(append([]string{}, closeTestIdentity...), args...)...)
	if err != nil {
		t.Error(err)
	}

	return output
}

func closeWriterFor(t *testing.T, service *Service, worker Worker) CloseResult {
	t.Helper()
	result, err := service.CloseWorkerResult(t.Context(), worker.ID, false)
	if err != nil {
		t.Fatal(err)
	}

	return result
}

func requireWorktreeKept(t *testing.T, service *Service, worker Worker, result CloseResult, reason string) {
	t.Helper()
	if result.WorktreeRemoved || result.BranchRemoved || !strings.Contains(result.WorktreeKept, reason) ||
		!strings.Contains(result.Message, "Kept its worktree "+worker.Worktree.Path) ||
		!strings.Contains(result.Message, reason) {
		t.Fatalf("result = %+v, want the worktree kept because of %q", result, reason)
	}
	if _, err := os.Stat(worker.Worktree.Path); err != nil {
		t.Fatalf("the worktree is gone: %v", err)
	}
	if !branchExists(t, worker.Repository, worker.Worktree.Branch) {
		t.Fatal("the branch is gone")
	}
	if listed := archivedWorker(t, service, worker.ID); listed.WorktreeRemoved {
		t.Fatalf("worker = %+v, want its worktree kept", listed)
	}
}

func TestCloseRemovesTheWorktreeAndBranchOfAWriterThatChangedNothing(t *testing.T) {
	t.Parallel()
	service, worker := startFinishedWriter(t, initStartupTestRepository(t), nil)

	result := closeWriterFor(t, service, worker)

	if !result.WorktreeRemoved || !result.BranchRemoved || result.WorktreeKept != "" ||
		!strings.Contains(result.Message, "in the archive (TUI Ctrl+Y)") ||
		!strings.Contains(result.Message, "Removed its unchanged worktree "+worker.Worktree.Path+" and branch "+worker.Worktree.Branch) {
		t.Fatalf("result = %+v", result)
	}
	if _, err := os.Lstat(worker.Worktree.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the worktree remains: %v", err)
	}
	if branchExists(t, worker.Repository, worker.Worktree.Branch) {
		t.Fatal("the branch remains")
	}
	if registered := closeGit(t, worker.Repository, "worktree", "list", "--porcelain"); strings.Contains(registered, worker.Worktree.Path) {
		t.Fatalf("Git still registers the worktree:\n%s", registered)
	}
	if archived := archivedWorker(t, service, worker.ID); !archived.WorktreeRemoved {
		t.Fatalf("archived worker = %+v, want its worktree marked removed", archived)
	}
}

func archivedWorker(t *testing.T, service *Service, workerID string) Worker {
	t.Helper()
	service.mu.Lock()
	defer service.mu.Unlock()

	run, err := service.workerLocked(workerID)
	if err != nil {
		t.Fatal(err)
	}

	return run.worker
}

func TestCloseByTheCoordinatingAgentRemovesTheUnchangedWorktreeToo(t *testing.T) {
	t.Parallel()
	service, worker := startFinishedWriter(t, initStartupTestRepository(t), nil)

	result, err := service.CloseSessionWorkerResult(t.Context(), worker.ID)
	if err != nil {
		t.Fatal(err)
	}

	if !result.WorktreeRemoved || !result.BranchRemoved {
		t.Fatalf("result = %+v", result)
	}
	if _, err := os.Lstat(worker.Worktree.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the worktree remains: %v", err)
	}
}

func TestCloseKeepsTheWorktreeOfAWriterThatHoldsWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		work   func(t *testing.T, checkout string)
		reason string
	}{
		{"untracked file", func(t *testing.T, checkout string) {
			if err := os.WriteFile(filepath.Join(checkout, "notes.txt"), []byte("work"), 0o600); err != nil {
				t.Error(err)
			}
		}, "uncommitted files"},
		{"staged file", func(t *testing.T, checkout string) {
			if err := os.WriteFile(filepath.Join(checkout, "notes.txt"), []byte("work"), 0o600); err != nil {
				t.Error(err)
			}
			closeGit(t, checkout, "add", "notes.txt")
		}, "uncommitted files"},
		{"commit beyond the base", func(t *testing.T, checkout string) {
			closeGit(t, checkout, "commit", "-q", "--allow-empty", "-m", "Worker commit")
		}, "unmerged commits"},
		{"commit reset away", func(t *testing.T, checkout string) {
			closeGit(t, checkout, "commit", "-q", "--allow-empty", "-m", "Worker commit")
			closeGit(t, checkout, "reset", "-q", "--hard", "HEAD~1")
		}, "reflog holds commits that are no longer on it"},
		{"stash", func(t *testing.T, checkout string) {
			if err := os.WriteFile(filepath.Join(checkout, "notes.txt"), []byte("work"), 0o600); err != nil {
				t.Error(err)
			}
			closeGit(t, checkout, "stash", "push", "--include-untracked", "-m", "saved work")
		}, "has a stash"},
		{"merge in progress", func(t *testing.T, checkout string) {
			gitDir := closeGit(t, checkout, "rev-parse", "--absolute-git-dir")
			head := closeGit(t, checkout, "rev-parse", "HEAD")
			if err := os.WriteFile(filepath.Join(gitDir, "MERGE_HEAD"), []byte(head+"\n"), 0o600); err != nil {
				t.Error(err)
			}
		}, "unfinished (merge)"},
		{"rebase in progress", func(t *testing.T, checkout string) {
			gitDir := closeGit(t, checkout, "rev-parse", "--absolute-git-dir")
			if err := os.Mkdir(filepath.Join(gitDir, "rebase-merge"), 0o700); err != nil {
				t.Error(err)
			}
		}, "unfinished (rebase)"},
		{"detached head", func(t *testing.T, checkout string) {
			closeGit(t, checkout, "checkout", "-q", "--detach")
		}, "branch has changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, worker := startFinishedWriter(t, initStartupTestRepository(t), tc.work)

			result := closeWriterFor(t, service, worker)

			requireWorktreeKept(t, service, worker, result, tc.reason)
			if !archivedWorker(t, service, worker.ID).Closed {
				t.Fatal("the worker was not closed")
			}
		})
	}
}

func TestCloseKeepsTheFilesOfAWriterWhoseWorkIsNotCommitted(t *testing.T) {
	t.Parallel()
	service, worker := startFinishedWriter(t, initStartupTestRepository(t), func(t *testing.T, checkout string) {
		if err := os.WriteFile(filepath.Join(checkout, "notes.txt"), []byte("work in progress"), 0o600); err != nil {
			t.Error(err)
		}
	})

	closeWriterFor(t, service, worker)

	data, err := os.ReadFile(filepath.Join(worker.Worktree.Path, "notes.txt"))
	if err != nil || string(data) != "work in progress" {
		t.Fatalf("the writer's file = %q, %v", data, err)
	}
}

func TestCloseDoesNotCountFilesGitIgnoresAsWork(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("*.log\nbuild/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	closeGit(t, repo, "add", ".gitignore")
	closeGit(t, repo, "commit", "-qm", "Ignore build output")

	service, worker := startFinishedWriter(t, repo, func(t *testing.T, checkout string) {
		if err := os.Mkdir(filepath.Join(checkout, "build"), 0o700); err != nil {
			t.Error(err)
		}
		for _, name := range []string{"build/output.bin", "test.log"} {
			if err := os.WriteFile(filepath.Join(checkout, name), []byte("generated"), 0o600); err != nil {
				t.Error(err)
			}
		}
	})

	result := closeWriterFor(t, service, worker)

	if !result.WorktreeRemoved || !result.BranchRemoved {
		t.Fatalf("result = %+v, want a worktree with only ignored files removed", result)
	}
	if !reflect.DeepEqual(result.IgnoredFilesRemoved, []string{"build/", "test.log"}) ||
		!strings.Contains(result.Message, "(ignored files deleted: build/, test.log)") ||
		strings.Contains(result.Message, "unchanged") {
		t.Fatalf("result = %+v, want the ignored files named and the worktree not called unchanged", result)
	}
	if _, err := os.Lstat(worker.Worktree.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the worktree remains: %v", err)
	}
}

func TestCloseLeavesAWorktreeAnotherProcessUsesAsItsWorkingDirectory(t *testing.T) {
	t.Parallel()
	service, worker := startFinishedWriter(t, initStartupTestRepository(t), nil)

	sleeper := exec.Command("sleep", "60")
	sleeper.Dir = worker.Worktree.Path
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		sleeper.Process.Kill()
		sleeper.Wait()
	})

	result := closeWriterFor(t, service, worker)

	requireWorktreeKept(t, service, worker, result, "another process has it as its working directory")

	// Closing again once the process is gone removes what the first close left.
	sleeper.Process.Kill()
	sleeper.Wait()
	again := closeWriterFor(t, service, worker)
	if !again.WorktreeRemoved || !again.BranchRemoved {
		t.Fatalf("second close = %+v, want the worktree removed once nothing uses it", again)
	}
}

func TestCloseKeepsARestoredWorktree(t *testing.T) {
	t.Parallel()
	service, worker := startFinishedWriter(t, initStartupTestRepository(t), nil)
	service.mu.Lock()
	service.workers[0].worker.Worktree.Restored = true
	service.mu.Unlock()

	result := closeWriterFor(t, service, worker)

	requireWorktreeKept(t, service, worker, result, "base commit is unknown")
}

func TestCloseKeepsAWorktreeThatGitCannotRemoveWithoutForce(t *testing.T) {
	t.Parallel()
	service, worker := startFinishedWriter(t, initStartupTestRepository(t), nil)
	// A locked worktree is not the orchestrator's to unlock.
	closeGit(t, worker.Repository, "worktree", "lock", worker.Worktree.Path)

	result := closeWriterFor(t, service, worker)

	requireWorktreeKept(t, service, worker, result, "locked")
}

func TestCloseOfAReaderAnswersWithoutAWorktreeNote(t *testing.T) {
	t.Parallel()
	service := newRejectingService(t, &rejectingBackend{rejectFrom: 99})
	receipt, err := service.Start(StartInput{
		Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Role: readOnly,
		Model: "github-copilot/gpt-5.6-luna", Task: "Look around",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Wait(t.Context(), receipt.RequestID); err != nil {
		t.Fatal(err)
	}

	result, err := service.CloseWorkerResult(t.Context(), receipt.WorkerID, false)
	if err != nil {
		t.Fatal(err)
	}

	if result.WorktreeRemoved || result.WorktreeKept != "" || strings.Contains(result.Message, "worktree") {
		t.Fatalf("result = %+v", result)
	}
}

func TestCloseAfterAServiceRestartRemovesTheUnchangedWorktree(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	_, worker, shutdown := startFinishedWriterIn(t, stateDir, initStartupTestRepository(t), nil)
	shutdown()

	restarted := restartService(t, stateDir)
	result, err := restarted.CloseWorkerResult(t.Context(), worker.ID, false)
	if err != nil {
		t.Fatal(err)
	}

	if !result.WorktreeRemoved || !result.BranchRemoved || !strings.Contains(result.Message, "Removed its unchanged worktree") {
		t.Fatalf("result = %+v, want the worktree removed after a restart", result)
	}
	if _, err := os.Lstat(worker.Worktree.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the worktree remains: %v", err)
	}
	if branchExists(t, worker.Repository, worker.Worktree.Branch) {
		t.Fatal("the branch remains")
	}
}

func TestCloseAfterAServiceRestartKeepsAWorktreeThatHoldsWork(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	_, worker, shutdown := startFinishedWriterIn(t, stateDir, initStartupTestRepository(t), func(t *testing.T, checkout string) {
		if err := os.WriteFile(filepath.Join(checkout, "notes.txt"), []byte("work"), 0o600); err != nil {
			t.Error(err)
		}
	})
	shutdown()

	restarted := restartService(t, stateDir)
	result, err := restarted.CloseWorkerResult(t.Context(), worker.ID, false)
	if err != nil {
		t.Fatal(err)
	}

	requireWorktreeKept(t, restarted, worker, result, "uncommitted files")
}

func TestCloseKeepsABranchThatMovedBeyondItsBase(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	service, worker := startFinishedWriter(t, repo, func(t *testing.T, checkout string) {
		base := closeGit(t, repo, "rev-parse", "--abbrev-ref", "HEAD")
		closeGit(t, repo, "commit", "-q", "--allow-empty", "-m", "Later commit of the base branch")
		closeGit(t, checkout, "merge", "-q", "--ff-only", base)
	})

	result := closeWriterFor(t, service, worker)

	requireWorktreeKept(t, service, worker, result, "moved beyond its base")
}

func TestCloseNamesAtMostFiveIgnoredEntries(t *testing.T) {
	t.Parallel()
	names := []string{"a/", "b/", "c.log", "d/", "e.log", "f/", "g.log"}
	if got, want := ignoredFilesNote(names), " (ignored files deleted: a/, b/, c.log, d/, e.log and 2 more)"; got != want {
		t.Fatalf("note = %q, want %q", got, want)
	}
	if got := ignoredFilesNote(nil); got != "" {
		t.Fatalf("note = %q, want none", got)
	}
}

func TestProcessListingCutShortByItsTimeoutIsNotTrusted(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if processes, err := processesInDirectory(ctx, t.TempDir()); err == nil {
		t.Fatalf("processes = %v, want an error for a listing that did not finish", processes)
	}
}

func TestCloseFlagsALinkInPlaceOfWriterOutput(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	commitTestFile(t, repo, ".gitignore", "/.bo-out\n", "Ignore local output")
	service, writer := startFinishedWriter(t, repo, nil)
	output := filepath.Join(writer.Worktree.Path, ".bo-out")
	if err := os.Symlink("missing", output); err != nil {
		t.Fatal(err)
	}

	requireWorktreeKept(t, service, writer, closeWriterFor(t, service, writer), ".bo-out is a symbolic link")
	if target, err := os.Readlink(output); err != nil || target != "missing" {
		t.Fatalf("output link after close = %q, %v", target, err)
	}
}
