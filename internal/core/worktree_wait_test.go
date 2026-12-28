package core

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestWorktreeWaitDoesNotPublishAProvisionalCheckout(t *testing.T) {
	t.Parallel()
	backend := startupTestBackend{entered: make(chan struct{})}
	s := newStartupTestService(t, t.TempDir(), backend)
	input := StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Role: writing,
		WorkerOwner: WorkerOwner{OwnerID: "owner"}, Task: "Write", SubmissionID: "writer"}
	start, err := s.StartForCoordinator(input)
	if err != nil {
		t.Fatal(err)
	}
	waitForStartupBackend(t, s, start.RequestID, backend.entered)
	if tree := s.List().Workers[0].Worktree; tree == nil {
		t.Fatal("expected a provisional checkout before runtime activation")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	if tree, err := s.WaitForWorktree(ctx, start.WorkerID, "owner"); !errors.Is(err, context.DeadlineExceeded) || tree != (ReadyWorktree{}) {
		t.Fatalf("abandoned wait = %+v, %v", tree, err)
	}
	if _, err := s.Cancel(start.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	if result, err := s.Wait(t.Context(), start.RequestID); err != nil || result.Status != canceled {
		t.Fatalf("canceled start = %+v, %v", result, err)
	}
	if retry, err := s.StartForCoordinator(input); err != nil || retry.WorkerID != start.WorkerID || retry.RequestID != start.RequestID || retry.WorktreeState != "pending" {
		t.Fatalf("replayed admission = %+v, %v", retry, err)
	}
	if tree, err := s.WaitForWorktree(t.Context(), start.WorkerID, "owner"); err == nil || !strings.Contains(err.Error(), start.RequestID) || tree != (ReadyWorktree{}) {
		t.Fatalf("owner after rollback = %+v, %v", tree, err)
	}
	if tree, err := s.WaitForWorktree(t.Context(), start.WorkerID, "other"); err != ErrWorkerNotFound || tree != (ReadyWorktree{}) {
		t.Fatalf("other conversation after rollback = %+v, %v", tree, err)
	}
}
