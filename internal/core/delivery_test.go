package core

import (
	"reflect"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestWaitAnyBundleIncludesStoredWorkerSettingsAfterStartupFailure(t *testing.T) {
	t.Parallel()
	const owner = "test-conversation"
	state := t.TempDir()
	worker := Worker{
		ID: "worker_failed", WorkerIdentity: WorkerIdentity{Name: "Writer"}, Profile: "writer",
		Role: writing, Runtime: RuntimeOpenCode, StartPolicy: worker.StartPolicy{AskApprovals: true}, StartupFailed: true,
		WorktreeRemoved: true,
		ModelSettings:   codex.ModelSettings{Model: "provider/model", Effort: "high"},
		WorkerOwner:     WorkerOwner{OwnerID: owner},
		StartAccess:     worker.StartAccess{ReadPaths: []string{"/fixture/spec"}},
	}
	request := Request{
		Receipt: Receipt{WorkerID: worker.ID, RequestID: "request_failed", Runtime: worker.Runtime},
		Status:  failed, Error: "Runtime failed to start.",
	}
	persistence := newRequestState(state)
	worker.LatestRequestID = request.RequestID
	worker.RequestIDs = []string{request.RequestID}
	if err := persistence.writeRecord(worker, request); err != nil {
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
	if status.Role != writing || !status.AskApprovals || !reflect.DeepEqual(status.ReadPaths, worker.ReadPaths) {
		t.Fatalf("status lost stored start settings: %+v", status.RequestWorkerStatus)
	}

	bundle, err := service.WaitAnyBundle(t.Context(), owner, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	results := bundle.Statuses
	if len(results) != 1 || results[0].RequestID != request.RequestID {
		t.Fatalf("delivery = %+v", results)
	}
	if got := results[0].CoordinatorResult(false).RequestWorkerStatus; !reflect.DeepEqual(got, status.RequestWorkerStatus) {
		t.Fatalf("delivery worker settings = %+v, status settings = %+v", got, status.RequestWorkerStatus)
	}
}

func TestFailedReviewerStatusOmitsInheritedReadPaths(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	reviewer := Worker{
		ID: "worker_reviewer", Runtime: RuntimeCodex, Role: readOnly, ReviewOf: "request_writer",
		StartupFailed: true, StartAccess: worker.StartAccess{ReadPaths: []string{"/fixture/spec"}},
	}
	request := Request{
		Receipt: Receipt{WorkerID: reviewer.ID, RequestID: "request_reviewer", Runtime: reviewer.Runtime},
		Status:  failed, Error: "Runtime failed to start.",
	}
	persistence := newRequestState(dir)
	reviewer.LatestRequestID = request.RequestID
	reviewer.RequestIDs = []string{request.RequestID}
	if err := persistence.writeRecord(reviewer, request); err != nil {
		t.Fatal(err)
	}
	service := newProfileTestService(t, t.Context(), dir)
	status, err := service.Status(request.RequestID)
	if err != nil || len(status.ReadPaths) != 0 {
		t.Fatalf("failed reviewer exposed inherited paths: %+v, %v", status, err)
	}
}
