package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestWorkerOwnerLabelFollowsTransferAndSurvivesRecovery(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	ctx, stop := context.WithCancel(t.Context())
	service, err := NewService(ctx, state, "", "")
	if err != nil {
		stop()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stop()
		service.WaitForShutdown()
	})
	service.backends.Register(worker.OpenCode, reopeningBackend{})

	const oldOwner = "abcdef123456"
	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode,
		Task: "Start from an older CLI", WorkerOwner: WorkerOwner{OwnerID: oldOwner}})
	if err != nil {
		t.Fatal(err)
	}
	waitForOwnerTestRequest(t, service, receipt)
	requireSnapshotOwner(t, service, receipt.WorkerID, oldOwner, "abcdef12")

	followup, err := service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Transfer the worker",
		WorkerOwner: WorkerOwner{OwnerID: "new-owner", OwnerLabel: "Next project"}}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	waitForOwnerTestRequest(t, service, followup)
	requireSnapshotOwner(t, service, receipt.WorkerID, "new-owner", "Next project")

	userRequest, err := service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Continue from the TUI"}, User)
	if err != nil {
		t.Fatal(err)
	}
	waitForOwnerTestRequest(t, service, userRequest)

	stop()
	service.WaitForShutdown()

	record, err := os.ReadFile(filepath.Join(state, workerFilename(userRequest.WorkerID)))
	if err != nil {
		t.Fatal(err)
	}
	var persisted map[string]json.RawMessage
	if err := json.Unmarshal(record, &persisted); err != nil {
		t.Fatal(err)
	}
	if string(persisted["worker_owner"]) != `"new-owner"` || string(persisted["worker_owner_label"]) != `"Next project"` {
		t.Fatalf("worker record did not persist the owner ID and label: %s", record)
	}

	restored := restartService(t, state)
	requireSnapshotOwner(t, restored, receipt.WorkerID, "new-owner", "Next project")

	snapshot, err := json.Marshal(restored.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	var decoded Snapshot
	if err := json.Unmarshal(snapshot, &decoded); err != nil {
		t.Fatal(err)
	}
	if got := decoded.Workers[0]; got.OwnerID != "new-owner" || got.OwnerLabel != "Next project" {
		t.Fatalf("snapshot JSON lost the owner: %+v", got)
	}
}

func TestWorkerOwnerLabelRecoversFromOlderRecords(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	repository := t.TempDir()
	record := `{"worker":{"id":"worker_old","role":"read-only","repository":` +
		strconv.Quote(repository) + `},"request":{"worker_id":"worker_old","request_id":"request_old",
		"status":"completed","task":"Original task"},"worker_owner":"abcdefgh1234","delivered":true}`
	if err := os.WriteFile(filepath.Join(state, "request_old.json"), []byte(record), 0600); err != nil {
		t.Fatal(err)
	}

	requireSnapshotOwner(t, restartService(t, state), "worker_old", "abcdefgh1234", "abcdefgh")
}

func waitForOwnerTestRequest(t *testing.T, service *Service, receipt Receipt) {
	t.Helper()
	if result, err := service.Wait(t.Context(), receipt.RequestID); err != nil || result.Status != completed {
		t.Fatalf("request %s = %+v, %v", receipt.RequestID, result, err)
	}
}

func requireSnapshotOwner(t *testing.T, service *Service, workerID, ownerID, label string) {
	t.Helper()
	for _, worker := range service.Snapshot().Workers {
		if worker.ID == workerID {
			if worker.OwnerID != ownerID || worker.OwnerLabel != label {
				t.Fatalf("worker %s owner = %q / %q, want %q / %q", workerID, worker.OwnerID, worker.OwnerLabel, ownerID, label)
			}
			return
		}
	}
	t.Fatalf("worker %s missing from snapshot", workerID)
}
