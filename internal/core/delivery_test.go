package core

import (
	"reflect"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/codex"
)

func TestWaitAnyStatusIncludesStoredWorkerSettingsAfterStartupFailure(t *testing.T) {
	const owner = "test-conversation"
	state := t.TempDir()
	worker := Worker{
		ID: "worker_failed", WorkerIdentity: WorkerIdentity{Name: "Writer"}, Profile: "writer",
		Role: writing, Runtime: RuntimeOpenCode, AskApprovals: true, StartupFailed: true,
		WorktreeRemoved: true,
		ModelSettings:   codex.ModelSettings{Model: "provider/model", Effort: "high"},
		WorkerOwner:     WorkerOwner{OwnerID: owner},
	}
	request := Request{
		Receipt: Receipt{WorkerID: worker.ID, RequestID: "request_failed", Runtime: worker.Runtime},
		Status:  failed, Error: "Runtime failed to start.",
	}
	persistence := Service{stateDir: state}
	if err := persistence.persist(worker, request); err != nil {
		t.Fatal(err)
	}
	service, err := NewService(t.Context(), state, "", "")
	if err != nil {
		t.Fatal(err)
	}

	status, err := service.Status(request.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if status.Role != writing || !status.AskApprovals {
		t.Fatalf("status lost the stored role or approval setting: %+v", status.RequestWorkerStatus)
	}

	results, err := service.WaitAnyStatus(t.Context(), owner)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].RequestID != request.RequestID {
		t.Fatalf("delivery = %+v", results)
	}
	if got := results[0].CoordinatorResult(false).RequestWorkerStatus; !reflect.DeepEqual(got, status.RequestWorkerStatus) {
		t.Fatalf("delivery worker settings = %+v, status settings = %+v", got, status.RequestWorkerStatus)
	}
}
