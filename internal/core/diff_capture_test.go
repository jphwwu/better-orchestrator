package core

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// interceptGit puts a git first in PATH that runs script before the real git.
// The script sees the arguments of the call and can exit to make it fail;
// $CALLS is a file it can count calls in, whose path is returned.
func interceptGit(t *testing.T, script string) (calls string) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	calls = filepath.Join(dir, "calls")
	content := fmt.Sprintf("#!/bin/sh\nCALLS=%q\n%s\nexec %q \"$@\"\n", calls, script, git)
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(content), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	return calls
}

// failGitConfig makes the first calls of the Git command every step of a
// capture begins with fail.
func failGitConfig(calls int) string {
	return fmt.Sprintf(`case "$*" in *"config --name-only"*)
	echo x >> "$CALLS"
	if [ "$(wc -l < "$CALLS")" -le %d ]; then exit 1; fi
esac`, calls)
}

func startDiffReview(t *testing.T, backend startupTestBackend) (*Service, string, Receipt) {
	t.Helper()
	stateDir := t.TempDir()
	repo := initStartupTestRepository(t)
	commitTestFile(t, repo, "a.txt", "one\n", "First")
	service := newStartupTestService(t, stateDir, backend)
	receipt, err := service.Start(StartInput{Repository: repo, Runtime: RuntimeOpenCode, DiffBase: "HEAD~1", Task: "Review"})
	if err != nil {
		t.Fatal(err)
	}
	return service, stateDir, receipt
}

func TestWorkerDoesNotStartWithoutItsDiff(t *testing.T) {
	interceptGit(t, failGitConfig(1000))
	entered := make(chan struct{})
	service, stateDir, receipt := startDiffReview(t, startupTestBackend{entered: entered})

	result, err := service.Wait(t.Context(), receipt.RequestID)

	if err != nil || result.Status != failed {
		t.Fatalf("request = %+v, %v, want a failed start", result, err)
	}
	for _, want := range []string{"HEAD~1", "git config", "did not start"} {
		if !strings.Contains(result.Error, want) {
			t.Errorf("error = %q, want it to mention %q", result.Error, want)
		}
	}
	select {
	case <-entered:
		t.Error("the runtime opened without a diff")
	default:
	}
	if entries, _ := filepath.Glob(filepath.Join(stateDir, ".review-*")); len(entries) != 0 {
		t.Errorf("snapshots = %v, want none", entries)
	}
}

func TestDiffCaptureIsTriedOnceMore(t *testing.T) {
	// The first attempt fails while it reads the revision and the log.
	interceptGit(t, failGitConfig(2))
	entered := make(chan struct{})
	service, stateDir, receipt := startDiffReview(t, startupTestBackend{entered: entered})

	finished := make(chan Request, 1)
	go func() {
		result, _ := service.Wait(t.Context(), receipt.RequestID)
		finished <- result
	}()
	select {
	case <-entered:
	case result := <-finished:
		t.Fatalf("the start ended with %q, want the second attempt to have the diff", result.Error)
	}

	patch, err := os.ReadFile(filepath.Join(stateDir, ".review-"+receipt.WorkerID, "committed.patch"))
	if err != nil || !strings.Contains(string(patch), "+one") {
		t.Errorf("committed.patch = %q, %v", patch, err)
	}
}

func TestSlowStepLeavesTheOtherStepsTheirTime(t *testing.T) {
	repo := initStartupTestRepository(t)
	commitTestFile(t, repo, "a.txt", "one\n", "First")
	diff, err := resolveDiffBase(t.Context(), repo, "HEAD~1")
	if err != nil {
		t.Fatal(err)
	}
	limit := diffCaptureStepLimit
	diffCaptureStepLimit = 6 * time.Second
	t.Cleanup(func() { diffCaptureStepLimit = limit })
	// Only the revision asks for the status.
	interceptGit(t, `case "$*" in *" status "*) exec sleep 30 ;; esac`)

	snapshot := captureDiffSnapshot(t.Context(), repo, *diff)

	if !strings.Contains(snapshot.CommitLog, "First") || !strings.Contains(snapshot.Changes.Committed.Patch, "+one") {
		t.Errorf("log = %q, patch = %q", snapshot.CommitLog, snapshot.Changes.Committed.Patch)
	}
	if snapshot.Changes.Unavailable != "" || snapshot.Incomplete == "" {
		t.Errorf("unavailable = %q, incomplete = %q, want only a note", snapshot.Changes.Unavailable, snapshot.Incomplete)
	}
}

func TestWorkerDoesNotStartAfterHEADMoved(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	commitTestFile(t, repo, "a.txt", "one\n", "First")
	diff, err := resolveDiffBase(t.Context(), repo, "HEAD~1")
	if err != nil {
		t.Fatal(err)
	}
	commitTestFile(t, repo, "a.txt", "one\ntwo\n", "Second")

	_, err = captureDiff(t.Context(), repo, *diff)

	if err == nil || !strings.Contains(err.Error(), "moved") {
		t.Fatalf("error = %v, want it to say that HEAD moved", err)
	}
}

func TestCanceledStartStopsTheDiffCapture(t *testing.T) {
	const firstEntry = "x\n"
	// Only the first call may create the log and wait for permission to write.
	calls := interceptGit(t, `case "$*" in *"config --name-only"*)
	if ! (set -C; : > "$CALLS") 2>/dev/null; then
		printf 'unexpected call\n' >> "$CALLS"
		exit 1
	fi
	read -r release < "$CALLS.release" || exit 1
	printf 'x\n' >> "$CALLS"
	exec sleep 30
esac`)
	gate := calls + ".release"
	if err := syscall.Mkfifo(gate, 0600); err != nil {
		t.Fatal(err)
	}
	// Hold both ends so opening the gate does not have to wait for Git.
	release, err := os.OpenFile(gate, os.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = release.Close() })

	service, _, receipt := startDiffReview(t, startupTestBackend{})
	released := false
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		made, err := os.ReadFile(calls)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		log := string(made)
		if released && log == firstEntry {
			break
		}
		if log != "" && (!released || !strings.HasPrefix(firstEntry, log)) {
			t.Fatalf("Git calls = %q, want only the first entry after releasing the log", made)
		}
		if err == nil && !released {
			status, err := service.Status(receipt.RequestID)
			if err != nil || status.finished() {
				t.Fatalf("request with an empty Git log = %+v, %v, want the start still pending", status, err)
			}
			if _, err := release.WriteString("write entry\n"); err != nil {
				t.Fatal(err)
			}
			released = true
		}
		if time.Now().After(deadline) {
			t.Fatal("the capture did not log its first Git call")
		}
	}

	if _, err := service.Cancel(receipt.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	result, err := service.Wait(t.Context(), receipt.RequestID)

	if err != nil || result.Status != canceled {
		t.Fatalf("request = %+v, %v, want canceled", result, err)
	}
	if made, err := os.ReadFile(calls); err != nil || string(made) != firstEntry {
		t.Errorf("Git calls = %q, %v, want no second attempt", made, err)
	}
}

func TestStartingWorkerIsListedWithItsActivity(t *testing.T) {
	interceptGit(t, `case "$*" in *"config --name-only"*) exec sleep 30 ;; esac`)
	service, _, receipt := startDiffReview(t, startupTestBackend{})

	deadline := time.Now().Add(30 * time.Second)
	for {
		workers := service.List().Workers
		if len(workers) != 1 || workers[0].ID != receipt.WorkerID || workers[0].Status != queued {
			t.Fatalf("workers = %+v, want the starting worker", workers)
		}
		if workers[0].LatestActivity == "Capturing the diff since HEAD~1" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("activity = %q", workers[0].LatestActivity)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, found := service.Snapshot().Requests[receipt.RequestID]; !found {
		t.Error("the TUI snapshot lacks the request of the starting worker")
	}

	if _, err := service.Cancel(receipt.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Wait(t.Context(), receipt.RequestID); err != nil {
		t.Fatal(err)
	}
}
