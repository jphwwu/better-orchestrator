package core

import (
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCloseOwnedWorkerRefusesBusyWorkerWithoutChangingItsState(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, want string }{
		{"status working", "worker is working"},
		{"active request", "active request"},
		{"queued request", "queued request"},
		{"pending approval", "pending approval"},
		{"pending question", "pending question"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := &workerRun{worker: Worker{ID: "worker", Status: ready, WorkerOwner: WorkerOwner{OwnerID: "owner"}}}
			request := &requestRun{}
			service := &Service{context: t.Context(), requestState: requestState{workers: []*workerRun{run}}}
			switch tc.name {
			case "status working":
				run.worker.Status = working
			case "active request":
				run.active = request
			case "queued request":
				run.queue = []*requestRun{request}
			case "pending approval":
				service.pendingApprovals = map[string]pendingApproval{"approval": {worker: run, request: request}}
			case "pending question":
				service.pendingQuestions = map[string]pendingQuestion{"question": {worker: run, request: request}}
			}

			before := run.worker.snapshot()
			active, queued := run.active, len(run.queue)
			approvals, questions := len(service.pendingApprovals), len(service.pendingQuestions)
			err := service.CloseOwnedWorker(t.Context(), run.worker.ID, "owner")
			if !errors.Is(err, ErrWorkerCloseRefused) || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "use cancel") {
				t.Fatalf("close returned %v, want %q and a pointer to cancel", err, tc.want)
			}
			if !reflect.DeepEqual(before, run.worker.snapshot()) || run.active != active || len(run.queue) != queued ||
				len(service.pendingApprovals) != approvals || len(service.pendingQuestions) != questions {
				t.Fatal("refusal changed the worker or its unfinished work")
			}
		})
	}
}

func TestArchivePreservesFirstCloserAndRequestReply(t *testing.T) {
	t.Parallel()
	for _, actor := range []Sender{User, Coordinator} {
		t.Run(string(actor), func(t *testing.T) {
			dir := t.TempDir()
			request := Request{Receipt: Receipt{WorkerID: "worker", RequestID: "request_saved"}, Status: completed, Reply: "Saved reply"}
			record := historyRecord{Worker: Worker{ID: "worker", Role: readOnly}, Request: request,
				recordedWorkerOwner: recordedWorkerOwner{OwnerID: "owner"}}
			writeArchiveFixture(t, filepath.Join(dir, "request_saved.json"), record)
			service := restartService(t, dir)
			if actor == User {
				if err := service.CloseWorker(t.Context(), "worker"); err != nil {
					t.Fatal(err)
				}
			}
			if err := service.CloseOwnedWorker(t.Context(), "worker", "owner"); err != nil {
				t.Fatal(err)
			}
			if err := service.CloseWorker(t.Context(), "worker"); err != nil {
				t.Fatal(err)
			}

			archive := onlyArchivedConversation(t, dir)
			if archive.Worker.ClosedBy != actor || archive.Requests[request.RequestID].Reply != request.Reply || len(service.List().Workers) != 0 {
				t.Fatalf("close by %s: %+v", actor, archive)
			}
		})
	}
}

func TestCloseOwnedWorkerRefusesMissingOrDifferentOwnership(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ owner, caller, reason string }{
		{"", "caller", "no owning conversation"},
		{"owner", "", "requires a conversation identity"},
		{"owner", "caller", "another conversation"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			run := &workerRun{worker: Worker{ID: "worker", Status: ready, WorkerOwner: WorkerOwner{OwnerID: tc.owner}}}
			service := &Service{context: t.Context(), requestState: requestState{workers: []*workerRun{run}}}
			before := run.worker.snapshot()
			err := service.CloseOwnedWorker(t.Context(), run.worker.ID, tc.caller)
			if !errors.Is(err, ErrWorkerCloseRefused) || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("close returned %v, want %q", err, tc.reason)
			}
			if !reflect.DeepEqual(before, run.worker.snapshot()) {
				t.Fatal("refusal changed the worker")
			}
		})
	}
}

func TestCloseOwnedWorkerChecksOwnershipEvenAfterClosure(t *testing.T) {
	t.Parallel()
	run := &workerRun{worker: Worker{ID: "worker", Closed: true, ClosedBy: User, WorkerOwner: WorkerOwner{OwnerID: "owner"}}}
	service := &Service{context: t.Context(), requestState: requestState{workers: []*workerRun{run}}}
	for _, caller := range []string{"", "foreign"} {
		if err := service.CloseOwnedWorker(t.Context(), run.worker.ID, caller); !errors.Is(err, ErrWorkerCloseRefused) {
			t.Fatalf("caller %q close returned %v", caller, err)
		}
	}
	if err := service.CloseOwnedWorker(t.Context(), run.worker.ID, "owner"); err != nil || run.worker.ClosedBy != User {
		t.Fatalf("repeated close returned %v, closed by %q", err, run.worker.ClosedBy)
	}
}

func TestCloseOwnedWorkerAsksToWaitForARunningCancel(t *testing.T) {
	t.Parallel()
	run := &workerRun{worker: Worker{ID: "worker", Status: canceling, WorkerOwner: WorkerOwner{OwnerID: "owner"}}}
	service := &Service{context: t.Context(), requestState: requestState{workers: []*workerRun{run}}}

	err := service.CloseOwnedWorker(t.Context(), run.worker.ID, "owner")
	if !errors.Is(err, ErrWorkerCloseRefused) || !IsWorkerCanceling(err) || !strings.Contains(err.Error(), "close --wait") || strings.Contains(err.Error(), "use cancel") {
		t.Fatalf("close returned %v", err)
	}
}

func TestCloseOwnedWorkerRefusesBothWorkersOfAnActiveCorrectionLoop(t *testing.T) {
	t.Parallel()
	loop := &CorrectionLoop{Rounds: []CorrectionRound{{WriterRequestID: "written", ReviewerRequestID: "reviewed"}}}
	root := &requestRun{request: Request{Receipt: Receipt{WorkerID: "writer", RequestID: "written"}, Status: completed, Correction: loop}}
	review := &requestRun{request: Request{Receipt: Receipt{WorkerID: "reviewer", RequestID: "reviewed"}, Status: completed, CorrectionRootID: "written"}}
	owner := WorkerOwner{OwnerID: "owner"}
	writer := &workerRun{worker: Worker{ID: "writer", Status: ready, LatestRequestID: "written", WorkerOwner: owner}}
	reviewer := &workerRun{worker: Worker{ID: "reviewer", Status: ready, LatestRequestID: "reviewed", WorkerOwner: owner}}
	service := &Service{context: t.Context(), requestState: requestState{workers: []*workerRun{writer, reviewer},
		requests: map[string]*requestRun{"written": root, "reviewed": review}}}

	for _, run := range service.workers {
		err := service.CloseOwnedWorker(t.Context(), run.worker.ID, "owner")
		if !errors.Is(err, ErrWorkerCloseRefused) || !strings.Contains(err.Error(), "correction loop") || !strings.Contains(err.Error(), "cancel") {
			t.Errorf("close of the %s returned %v", run.worker.ID, err)
		}
		if run.worker.Closed {
			t.Errorf("the %s was closed during its correction loop", run.worker.ID)
		}
	}

	loop.StopReason = "clean"
	if reason := service.busyReasonLocked(writer); reason != "" {
		t.Errorf("a stopped loop keeps the writer busy: %s", reason)
	}
}

func TestCloseSessionWorkerNeedsNoOwnerButAnIdleWorker(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	request := Request{Receipt: Receipt{WorkerID: "worker", RequestID: "request_saved"}, Status: completed, Reply: "Saved reply"}
	writeArchiveFixture(t, filepath.Join(dir, "request_saved.json"), historyRecord{Worker: Worker{ID: "worker", Role: readOnly}, Request: request})
	service := restartService(t, dir)
	run := service.workers[0]

	run.queue = []*requestRun{{}}
	err := service.CloseSessionWorker(t.Context(), "worker")
	if !errors.Is(err, ErrWorkerCloseRefused) || !strings.Contains(err.Error(), "queued request") || run.worker.Closed {
		t.Fatalf("close of a busy session worker returned %v, closed %t", err, run.worker.Closed)
	}

	run.queue = nil
	if err := service.CloseSessionWorker(t.Context(), "worker"); err != nil {
		t.Fatal(err)
	}
	if archive := onlyArchivedConversation(t, dir); archive.Worker.ClosedBy != Coordinator {
		t.Fatalf("archive names %q as the closer", archive.Worker.ClosedBy)
	}
}

func TestCloseIdleWorkerSkipsABusyWorkerThatTheUserMayStillClose(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	request := Request{Receipt: Receipt{WorkerID: "worker", RequestID: "request_saved"}, Status: completed, Reply: "Saved reply"}
	writeArchiveFixture(t, filepath.Join(dir, "request_saved.json"), historyRecord{Worker: Worker{ID: "worker", Role: readOnly}, Request: request})
	service := restartService(t, dir)
	run := service.workers[0]

	run.queue = []*requestRun{{}}
	err := service.CloseIdleWorker(t.Context(), "worker")
	if !errors.Is(err, ErrWorkerCloseRefused) || !strings.Contains(err.Error(), "queued request") || run.worker.Closed {
		t.Fatalf("idle close of a busy worker returned %v, closed %t", err, run.worker.Closed)
	}

	run.queue = nil
	if err := service.CloseIdleWorker(t.Context(), "worker"); err != nil {
		t.Fatal(err)
	}
	if archive := onlyArchivedConversation(t, dir); archive.Worker.ClosedBy != User {
		t.Fatalf("archive names %q as the closer", archive.Worker.ClosedBy)
	}
}
