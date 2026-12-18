package core

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestClosedListKeepsRequestIDsStatusAndCloseTimeAcrossRestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	worker := Worker{ID: "worker", Role: readOnly, Repository: "/repos/audit", WorkerIdentity: WorkerIdentity{RunLabel: "Release audit"}}
	owner := recordedWorkerOwner{OwnerID: "caller", OwnerLabel: "Audit"}
	wantIDs := []string{"request_first", "request_latest"}
	for i, id := range wantIDs {
		request := Request{Receipt: Receipt{WorkerID: worker.ID, RequestID: id}, Sequence: i + 1, Sender: Coordinator, Status: completed, Reply: "Saved " + id}
		if i == 0 {
			request.Status = failed
			request.Error = "The first request failed."
		}
		writeArchiveFixture(t, filepath.Join(dir, id+".json"), historyRecord{Worker: worker, Request: request, recordedWorkerOwner: owner})
	}
	service := restartService(t, dir)
	before := time.Now()
	if err := service.CloseOwnedWorker(t.Context(), worker.ID, "caller"); err != nil {
		t.Fatal(err)
	}
	after := time.Now()

	check := func(service *Service) time.Time {
		t.Helper()
		list := service.ListClosedWorkers("caller", false, "  Release   audit ")
		if len(list.Workers) != 1 {
			t.Fatalf("closed list = %+v, want one worker", list)
		}
		got := list.Workers[0]
		if got.ID != worker.ID || got.Name != "audit" || got.RunLabel != "Release audit" ||
			got.LatestRequestStatus != completed || !slices.Equal(got.RequestIDs, wantIDs) {
			t.Errorf("closed worker = %+v, want audit with requests %v and latest status completed", got, wantIDs)
		}
		if got.ClosedAt.Before(before) || got.ClosedAt.After(after) {
			t.Errorf("close time %s lies outside %s to %s", got.ClosedAt, before, after)
		}
		if got.OwnerID != "" || got.OwnerLabel != "Audit" {
			t.Errorf("closed worker owner = %+v, want its label only", got.WorkerOwner)
		}
		if open := service.ListWorkers("caller", false); len(open.Workers) != 0 {
			t.Errorf("open list = %+v, want no workers", open)
		}
		snapshot := service.SnapshotForRun("Release audit")
		if len(snapshot.ClosedWorkers) != 1 || snapshot.ClosedWorkers[0].ID != worker.ID || len(snapshot.Requests) != 0 {
			t.Errorf("run snapshot = %+v, want the closed worker without its requests", snapshot)
		}
		if snapshot := service.Snapshot(); len(snapshot.ClosedWorkers) != 0 {
			t.Errorf("ordinary snapshot includes closed workers: %+v", snapshot.ClosedWorkers)
		}
		for _, id := range wantIDs {
			request, err := service.Status(id)
			if err != nil || request.Reply != "Saved "+id {
				t.Errorf("status of %s = %+v, %v", id, request, err)
			}
		}

		return got.ClosedAt
	}

	closedAt := check(service)
	if restored := check(restartService(t, dir)); !restored.Equal(closedAt) {
		t.Errorf("restored close time = %s, want %s", restored, closedAt)
	}
}

func TestClosedListFiltersBeforeLimitingAndShowsNewestFirst(t *testing.T) {
	t.Parallel()
	now := time.Now()
	var service Service
	for i := range 53 {
		w := Worker{ID: fmt.Sprintf("worker_%02d", i), Closed: true, ClosedAt: now.Add(time.Duration(i) * time.Second),
			WorkerIdentity: WorkerIdentity{RunLabel: "Run"}, WorkerOwner: WorkerOwner{OwnerID: "caller"}}
		if i == 51 {
			w.OwnerID = "other"
		}
		if i == 52 {
			w.RunLabel = "Earlier run"
		}
		service.workers = append(service.workers, &workerRun{worker: w})
	}
	service.workers = append(service.workers, &workerRun{worker: Worker{ID: "legacy", Closed: true,
		WorkerIdentity: WorkerIdentity{RunLabel: "Run"}, WorkerOwner: WorkerOwner{OwnerID: "caller"}}})

	for _, tc := range []struct {
		all     bool
		newest  string
		oldest  string
		omitted int
	}{
		{false, "worker_50", "worker_01", 2},
		{true, "worker_51", "worker_02", 3},
	} {
		got := service.ListClosedWorkers("caller", tc.all, "Run")
		if len(got.Workers) != 50 || got.Omitted != tc.omitted {
			t.Fatalf("all=%t: got %d workers with %d omitted, want 50 with %d omitted", tc.all, len(got.Workers), got.Omitted, tc.omitted)
		}
		if got.Workers[0].ID != tc.newest || got.Workers[49].ID != tc.oldest {
			t.Errorf("all=%t: got range %s to %s, want %s to %s", tc.all, got.Workers[0].ID, got.Workers[49].ID, tc.newest, tc.oldest)
		}
		for i := 1; i < len(got.Workers); i++ {
			if !got.Workers[i-1].ClosedAt.After(got.Workers[i].ClosedAt) {
				t.Fatalf("workers %s and %s are out of close-time order", got.Workers[i-1].ID, got.Workers[i].ID)
			}
		}
	}
}
