package core

import (
	"context"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestEnderOnlyHeldWorktreeIsNotHandedOver(t *testing.T) {
	t.Parallel()
	f := newHoldFixtureOf(t, holdingBackend{new(atomic.Bool), new(atomic.Int32), true, true})
	f.backend.held.Store(true)
	receipt := f.startWriter(t)
	pollCondition(t, func() bool { return f.backend.runs.Load() == 1 })
	result, err := f.service.RestartRequest(t.Context(), RestartInput{RequestID: receipt.RequestID, Model: "provider/two"})
	if err != nil || result.WorkerID != "" || !strings.Contains(result.Message, errStillWrites.Error()) || result.WIPCommit != "" {
		t.Fatalf("restart = %+v, %v; want no new worker and the reason", result, err)
	}
	if f.backend.runs.Load() != 1 {
		t.Fatal("a replacement ran in the held worktree")
	}
}

func TestEnderOnlyUnconfirmedEndIsDeliveredAgainUntilAck(t *testing.T) {
	t.Parallel()
	f := newHoldFixtureOf(t, holdingBackend{new(atomic.Bool), new(atomic.Int32), false, true})
	f.backend.held.Store(true)
	owner := WorkerOwner{OwnerID: "owner-ender-only"}
	receipt, err := f.service.Start(StartInput{Repository: f.repo, Runtime: RuntimeOpenCode, Role: writing, Model: "provider/one", Task: "Write.", WorkerOwner: owner})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	first, err := f.service.WaitAnyBundle(ctx, owner.OwnerID, "", 0)
	if err != nil || len(first.Statuses) != 1 {
		t.Fatalf("wait = %+v, %v; want one failed result", first, err)
	}
	result := first.Statuses[0]
	if result.RequestID != receipt.RequestID || result.Status != failed || result.WorktreeOutcome != "unknown" || !strings.Contains(result.Error, errStillWrites.Error()) {
		t.Fatalf("result = %+v; want unconfirmed process failure", result)
	}
	// The first recipient left without acknowledging its response. A new
	// wait must still deliver this failure, with the original identity.
	again, err := f.service.WaitAnyBundle(ctx, owner.OwnerID, "", 0)
	if err != nil || !again.Repeat || again.ID != first.ID || len(again.Statuses) != 1 || again.Statuses[0].RequestID != receipt.RequestID || again.Statuses[0].Error != result.Error {
		t.Fatalf("replay = %+v, %v; want the same unconfirmed failure", again, err)
	}
	ackCtx, stop := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer stop()
	_, _ = f.service.WaitAnyBundle(ackCtx, owner.OwnerID, first.ID, 0)
	f.service.mu.Lock()
	delivered := f.service.requests[receipt.RequestID].request.delivered
	f.service.mu.Unlock()
	if !delivered {
		t.Fatal("ack did not confirm the failure")
	}
}

func TestEnderOnlyHeldWorktreeSurvivesConcurrentFollowUpAndClose(t *testing.T) {
	t.Parallel()
	f := newHoldFixtureOf(t, holdingBackend{new(atomic.Bool), new(atomic.Int32), false, true})
	f.backend.held.Store(true)
	receipt := f.startWriter(t)
	f.wait(t, receipt.RequestID)
	tree := f.worktree(t, receipt.WorkerID)
	start := make(chan struct{})
	results := make(chan error, 2)
	go func() {
		<-start
		next, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Go on."}, Coordinator)
		if err == nil {
			_, err = f.service.WaitStatus(t.Context(), next.RequestID)
		}
		results <- err
	}()
	go func() {
		<-start
		_, err := f.service.CloseWorkerResult(t.Context(), receipt.WorkerID, false)
		results <- err
	}()
	close(start)
	// Close may win and refuse the follow-up, or the follow-up may be
	// admitted but blocked. Neither order may let another turn run or
	// remove the unsettled checkout.
	<-results
	<-results
	if f.backend.runs.Load() != 1 {
		t.Fatal("another turn ran in the held worktree")
	}
	if _, err := os.Stat(tree.Path); err != nil {
		t.Fatalf("the held checkout was removed: %v", err)
	}
}
