package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWriterStartAllowsASlowWorktreeAdd(t *testing.T) {
	addEntered := interceptGit(t, `if [ "$5" = worktree ] && [ "$6" = add ]; then
		if [ -f "$CALLS" ]; then exec sleep 60; fi
		echo "Updating files: 8%" >&2
		touch "$CALLS"
		sleep 16
	fi`)
	backend := startupTestBackend{entered: make(chan struct{})}
	service, _, receipt := startCheckoutTestWriter(t, backend)

	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	waitForCheckoutTestGit(t, ctx, addEntered)
	checked := make(chan error, 1)
	go func() {
		workers := service.List().Workers
		if len(workers) != 1 || workers[0].ID != receipt.WorkerID || workers[0].Status != queued {
			checked <- fmt.Errorf("list did not show the queued writer: %+v", workers)
			return
		}
		if _, ok := service.Snapshot().Requests[receipt.RequestID]; !ok {
			checked <- errors.New("the TUI snapshot did not include the queued writer's request")
			return
		}
		_, err := service.Start(StartInput{Repository: workers[0].Repository, Runtime: RuntimeOpenCode, Role: writing, Task: "Start another writer"})
		checked <- err
	}()
	select {
	case err := <-checked:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("listing workers or accepting another start was blocked by the checkout")
	}

	select {
	case <-backend.entered:
	case <-ctx.Done():
		outcome, err := service.Status(receipt.RequestID)
		t.Fatalf("slow checkout did not reach the runtime: status = %s, error = %q, lookup error = %v", outcome.Status, outcome.Error, err)
	}
}

func TestWriterStartRemovesALockedWorktreeAndBranchAfterGitFails(t *testing.T) {
	interceptLockedWorktreeAdd(t, `echo "fixture checkout failed" >&2; exit 1`)
	service, repo, receipt := startCheckoutTestWriter(t, startupTestBackend{})

	outcome, err := service.Wait(t.Context(), receipt.RequestID)
	if err != nil || outcome.Status != failed || !strings.Contains(outcome.Error, "fixture checkout failed") {
		t.Fatalf("failed checkout outcome = %+v, %v", outcome, err)
	}
	assertCheckoutTestWorktreeGone(t, service, repo, receipt.WorkerID)
}

func TestWriterStartStopsGitAndRemovesItsWorktreeWhenCanceled(t *testing.T) {
	addEntered := interceptLockedWorktreeAdd(t, `exec sleep 60`)
	service, repo, receipt := startCheckoutTestWriter(t, startupTestBackend{})
	fixtureCtx, cancelFixture := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancelFixture()
	waitForCheckoutTestGit(t, fixtureCtx, addEntered)

	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	if _, err := service.Cancel(receipt.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	outcome, err := service.Wait(ctx, receipt.RequestID)
	if err != nil || outcome.Status != canceled {
		t.Fatalf("canceled checkout outcome = %+v, %v", outcome, err)
	}
	assertCheckoutTestWorktreeGone(t, service, repo, receipt.WorkerID)
}

func TestWorktreeAddDeadlineReportsOnlyTheTimeout(t *testing.T) {
	addEntered := interceptLockedWorktreeAdd(t, `echo "Updating files: 8%" >&2; exec sleep 60`)
	repo := initStartupTestRepository(t)
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})

	ctx, expire := context.WithCancelCause(t.Context())
	defer expire(nil)
	finished := make(chan error, 1)
	go func() {
		_, err := service.createWorktree(ctx, repo, "deadline", worktreeBase{})
		finished <- err
	}()
	fixtureCtx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	waitForCheckoutTestGit(t, fixtureCtx, addEntered)
	expire(context.DeadlineExceeded)
	err := <-finished
	if err == nil || err.Error() != "Creating the worktree took too long." {
		t.Errorf("checkout error = %v, want a single sentence about the timeout", err)
	}
	assertCheckoutTestWorktreeGone(t, service, repo, "deadline")
}

func TestWorktreeStartPreservesAPreexistingBranchAndRegistration(t *testing.T) {
	t.Parallel()
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	repo := initStartupTestRepository(t)
	const id = "preexisting"
	branch := workerBranch(id)
	gitFixture(t, repo, "branch", branch)
	if _, err := service.createWorktree(t.Context(), repo, id, worktreeBase{}); err == nil {
		t.Fatal("start accepted a preexisting branch")
	}
	if !branchExists(t, repo, branch) {
		t.Fatal("start deleted the preexisting branch")
	}

	root, err := service.worktreeRoot()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, id)
	gitFixture(t, repo, "worktree", "add", "--lock", path, branch)
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, repo, "branch", "-m", branch, "other")
	before := gitFixture(t, repo, "worktree", "list", "--porcelain")
	if _, err := service.createWorktree(t.Context(), repo, id, worktreeBase{}); err == nil {
		t.Fatal("start accepted a preexisting registration")
	}
	if after := gitFixture(t, repo, "worktree", "list", "--porcelain"); after != before {
		t.Fatalf("start changed a preexisting registration:\nBefore:\n%s\nAfter:\n%s", before, after)
	}
}

func startCheckoutTestWriter(t *testing.T, backend startupTestBackend) (*Service, string, Receipt) {
	t.Helper()
	repo := initStartupTestRepository(t)
	service := newStartupTestService(t, t.TempDir(), backend)
	receipt, err := service.Start(StartInput{Repository: repo, Runtime: RuntimeOpenCode, Role: writing, Task: "Start a writer"})
	if err != nil {
		t.Fatal(err)
	}
	return service, repo, receipt
}

// Leave a registration and its branch in the state that an interrupted add
// can leave behind. Git refuses to remove the locked checkout without two forces.
func interceptLockedWorktreeAdd(t *testing.T, afterLock string) string {
	t.Helper()
	return interceptGit(t, `if [ "$5" = worktree ] && [ "$6" = add ] && [ -z "$CHECKOUT_TEST_ADD" ]; then
		for arg in "$@"; do path="$last"; last="$arg"; done
		CHECKOUT_TEST_ADD=1 "$0" "$@" || exit $?
		"$0" -C "$4" worktree lock "$path" || exit $?
		touch "$CALLS"
		`+afterLock+`
	fi`)
}

func waitForCheckoutTestGit(t *testing.T, ctx context.Context, addEntered string) {
	t.Helper()
	for {
		if _, err := os.Stat(addEntered); err == nil {
			return
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		select {
		case <-ctx.Done():
			t.Fatal("git worktree add did not reach the fixture")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func assertCheckoutTestWorktreeGone(t *testing.T, service *Service, repo, id string) {
	t.Helper()
	root, err := service.worktreeRoot()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, id)
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("checkout path %s remains: %v", path, err)
	}
	if list := gitFixture(t, repo, "worktree", "list", "--porcelain"); strings.Contains(list, path) {
		t.Errorf("Git still lists the checkout: %s", list)
	}
	if branch := gitFixture(t, repo, "branch", "--list", workerBranch(id)); branch != "" {
		t.Errorf("branch remains: %s", branch)
	}
}
