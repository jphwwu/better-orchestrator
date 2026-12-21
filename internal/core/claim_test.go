package core

import (
	"context"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestClaimOnlyUnownedIdleWorker(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	service, err := NewService(ctx, state, "", "")
	if err != nil {
		t.Fatal(err)
	}
	service.backends.Register(worker.OpenCode, reopeningBackend{})
	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Task: "Original"})
	if err != nil {
		t.Fatal(err)
	}
	waitForOwnerTestRequest(t, service, receipt)

	if _, err := service.Status(receipt.RequestID); err != nil {
		t.Fatal(err)
	}

	id := receipt.WorkerID
	if _, err := service.ClaimWorker(id, WorkerOwner{}); err == nil {
		t.Fatal("accepted a missing owner")
	}
	owner := WorkerOwner{OwnerID: "first", OwnerLabel: "First chat"}
	for range 2 {
		if _, err := service.ClaimWorker(id, owner); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := service.ClaimWorker(id, WorkerOwner{OwnerID: "second"}); err == nil {
		t.Fatal("changed an existing owner")
	}
	stop()
	service.WaitForShutdown()

	restored := restartService(t, state)
	requireSnapshotOwner(t, restored, id, owner.OwnerID, owner.OwnerLabel)
	if len(restored.Snapshot().Requests) != 1 {
		t.Fatal("claim created a request")
	}
	restored.mu.Lock()
	pending, _, _ := restored.pendingDeliveriesInLocked(func(w Worker) bool { return w.OwnerID == owner.OwnerID })
	restored.mu.Unlock()
	if len(pending) != 1 || pending[0].request.RequestID != receipt.RequestID {
		t.Fatal("claim lost the unowned reply after a status read")
	}
}
