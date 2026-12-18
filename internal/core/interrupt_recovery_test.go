package core

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const (
	initialModel = "gpt-6.2-astra"
	queuedModel  = "gpt-6.2-sol"
)

// Leave the last interrupt running with the model change still queued behind it.
func queueModelBehindInterrupts(t *testing.T, count int) (*interruptFixture, Receipt) {
	t.Helper()
	f := &interruptFixture{T: t, Service: restartService(t, t.TempDir()), backend: newInterruptBackend(t, ""),
		owner: WorkerOwner{OwnerID: "owner"}}
	f.backends.Register(worker.Codex, f.backend)
	first, err := f.Start(StartInput{Repository: initStartupTestRepository(t), Task: "Initial task", Model: initialModel, WorkerOwner: f.owner})
	if err != nil {
		t.Fatal(err)
	}
	f.receipt = first
	if got := f.run().request.Current.Model; got != initialModel {
		t.Fatalf("first model = %q", got)
	}
	model := queuedModel
	last, err := f.Submit(SubmitInput{WorkerID: first.WorkerID, Task: "Queued task", Model: &model, WorkerOwner: f.owner}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	active := first
	for range count {
		next := f.submit("Urgent task", DeliveryInterrupt)
		if next.InterruptedRequestID != active.RequestID || f.run().request.RequestID != next.RequestID {
			t.Fatalf("expected %s to be interrupted by %+v", active.RequestID, next)
		}
		active = next
	}
	return f, last
}

func TestRestartKeepsTheLastQueuedRequestAndVerifiedModelAfterInterrupts(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name                  string
		interrupts            int
		running, verified     bool
		wantStatus, wantModel string
	}{
		{"completed", 1, true, true, completed, queuedModel},
		{"several interrupts", 3, true, true, completed, queuedModel},
		{"queued", 1, false, false, interrupted, initialModel},
		{"running before verification", 1, true, false, interrupted, initialModel},
		{"running after verification", 1, true, true, interrupted, queuedModel},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, last := queueModelBehindInterrupts(t, test.interrupts)
			if test.running {
				f.backend.replies <- "Urgent reply"
				req := f.run().request
				if req.RequestID != last.RequestID || req.Requested.Model != queuedModel {
					t.Fatalf("queued request = %s on %q", req.RequestID, req.Requested.Model)
				}
				if !strings.Contains(req.History, "Urgent reply") || strings.Contains(req.History, "Queued task") {
					t.Errorf("queued request history = %s", req.History)
				}
				if test.verified {
					if err := req.Verify(req.Requested); err != nil {
						t.Fatal(err)
					}
				}
				if test.wantStatus == completed {
					f.backend.replies <- "Queued reply"
					if got := f.wait(last.RequestID); got.Status != completed {
						t.Fatalf("queued request = %+v", got)
					}
				}
			}
			before := onlyWorker(t, f.Service)
			if before.LatestRequestID != last.RequestID || before.Model != test.wantModel {
				t.Fatalf("before restart: latest = %s, model = %s", before.LatestRequestID, before.Model)
			}

			// Copy the records before a graceful shutdown can change in-flight requests.
			f.Service = restartService(t, copyReviewRecords(t, f.stateDir))
			f.backend = newInterruptBackend(t, "")
			f.backends.Register(worker.Codex, f.backend)
			got := onlyWorker(t, f.Service)
			if got.LatestRequestID != last.RequestID || got.Model != test.wantModel || !slices.Equal(got.RequestIDs, before.RequestIDs) {
				t.Errorf("after restart: latest = %s, model = %s, requests = %v; want %s, %s, %v",
					got.LatestRequestID, got.Model, got.RequestIDs, last.RequestID, test.wantModel, before.RequestIDs)
			}
			if status := f.status(last.RequestID); status.Status != test.wantStatus {
				t.Errorf("last status = %s, want %s", status.Status, test.wantStatus)
			}
			f.submit("Follow-up", DeliveryQueue)
			follow := f.run().request
			if test.wantStatus == completed {
				queuedAt, urgentAt := strings.Index(follow.History, "Queued reply"), strings.Index(follow.History, "Urgent reply")
				if queuedAt < 0 || urgentAt < queuedAt {
					t.Errorf("history after restart lost submission order: %s", follow.History)
				}
			}
			if follow.Current.Model != test.wantModel || follow.Descriptor.Model != test.wantModel {
				t.Errorf("follow-up model = %q, descriptor = %q, want %q", follow.Current.Model, follow.Descriptor.Model, test.wantModel)
			}
			f.backend.replies <- "Done"
			f.wait(follow.RequestID)
		})
	}
}

func TestLateDeliveryRenameAndClosureAfterInterruptSurviveFurtherRestarts(t *testing.T) {
	t.Parallel()
	f, last := queueModelBehindInterrupts(t, 1)
	bundles := &bundleFixture{t: t, Service: f.Service}
	owner := f.owner.OwnerID
	first := bundles.wait(owner, "")
	requireBundle(t, first, false, f.receipt.RequestID)
	f.backend.replies <- "Urgent reply"
	req := f.run().request
	if err := req.Verify(req.Requested); err != nil {
		t.Fatal(err)
	}
	f.backend.failures <- errors.New("queued request failed")
	if got := f.wait(last.RequestID); got.Status != failed {
		t.Fatalf("queued request = %+v", got)
	}

	state := f.stateDir
	bundles.Service = restartService(t, state)
	next := bundles.wait(owner, first.ID)
	if slices.Contains(requestIDs(next), f.receipt.RequestID) {
		t.Fatal("late ack repeated the interrupted request")
	}
	bundles.Service = restartService(t, state)
	if !bundles.delivered(f.receipt.RequestID) {
		t.Error("late ack was lost on restart")
	}
	name := "Renamed"
	if _, err := bundles.RenameWorker(RenameInput{WorkerID: last.WorkerID, Name: &name}); err != nil {
		t.Fatal(err)
	}
	restored := restartService(t, state)
	if got := onlyWorker(t, restored); got.Name != name || got.Model != queuedModel || got.LatestRequestID != last.RequestID || got.LatestActivity != "Request failed" {
		t.Errorf("after rename: %s on %s, latest = %s (%s)", got.Name, got.Model, got.LatestRequestID, got.LatestActivity)
	}

	// Try a further change on a copy so the original can close with the failed request last.
	changed := restartService(t, copyReviewRecords(t, state))
	changed.backends.Register(worker.Codex, &modelFamilyBackend{})
	model := "gpt-6.3-astra"
	change, err := changed.Submit(SubmitInput{WorkerID: last.WorkerID, Task: "Change model again", Model: &model}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	assertModelReply(t, changed, change, model)
	if got := onlyWorker(t, restartService(t, changed.stateDir)); got.Model != model || got.Name != name || got.LatestRequestID != change.RequestID {
		t.Errorf("after model change: %s on %s, latest = %s", got.Name, got.Model, got.LatestRequestID)
	}

	if err := restored.CloseOwnedWorker(t.Context(), last.WorkerID, owner); err != nil {
		t.Fatal(err)
	}
	closed := restartService(t, state).ListClosedWorkers(owner, false, "").Workers
	if len(closed) != 1 || closed[0].LatestRequestID != last.RequestID || closed[0].LatestRequestStatus != failed {
		t.Errorf("closed list = %+v, want failed request %s", closed, last.RequestID)
	}
	if archived := onlyArchivedConversation(t, state).Worker; archived.Name != name || archived.LatestRequestID != last.RequestID || archived.Model != queuedModel {
		t.Errorf("archive: %s on %s, latest = %s", archived.Name, archived.Model, archived.LatestRequestID)
	}
}

func TestRecoveryOrdersWorkerRecordsIndependentlyOfFilenames(t *testing.T) {
	t.Parallel()
	for _, order := range [][]string{{"request_a", "request_b", "request_c"}, {"request_c", "request_b", "request_a"}} {
		first, last, urgent := order[0], order[1], order[2]
		for _, test := range []struct {
			name                               string
			revisions                          [3]int
			storedLatest, wantLatest, wantName string
		}{
			{"legacy", [3]int{}, last, last, "queued"},
			{"mixed", [3]int{91, 0, 0}, last, last, "late delivery"},
			{"rewritten oldest", [3]int{91, 90, 89}, last, last, "late delivery"},
			{"missing", [3]int{}, "", urgent, "interrupt"},
			{"unknown", [3]int{91, 90, 89}, "request_unknown", urgent, "late delivery"},
			{"foreign", [3]int{91, 90, 89}, "request_foreign", urgent, "late delivery"},
		} {
			t.Run(order[0]+"/"+test.name, func(t *testing.T) {
				dir := t.TempDir()
				write := func(id, owner, name, model, latest, status string, sequence, revision int) {
					w := Worker{ID: owner, Role: readOnly, LatestRequestID: latest}
					w.Name, w.Model = name, model
					r := Request{Receipt: Receipt{WorkerID: owner, RequestID: id}, Sender: Coordinator, Sequence: sequence, Status: status}
					record := map[string]any{"worker": w, "request": r}
					if revision != 0 {
						record["worker_revision"], record["worker_requests"] = revision, 3
					}
					writeArchiveFixture(t, filepath.Join(dir, id+".json"), record)
				}
				write(first, "worker", "late delivery", queuedModel, test.storedLatest, canceled, 1, test.revisions[0])
				write(last, "worker", "queued", queuedModel, last, failed, 2, test.revisions[1])
				latestAtInterrupt := test.storedLatest
				if test.revisions[0] != 0 {
					latestAtInterrupt = urgent
				}
				write(urgent, "worker", "interrupt", initialModel, latestAtInterrupt, completed, 3, test.revisions[2])
				write("request_foreign", "other", "other", initialModel, "", canceled, 1, 0)
				service := restartService(t, dir)
				if problems := service.HistoryProblems(); len(problems) != 0 {
					t.Fatal(problems)
				}
				workers := service.List().Workers
				if len(workers) != 2 {
					t.Fatalf("workers = %+v", workers)
				}
				got := workers[0]
				if got.ID != "worker" {
					got = workers[1]
				}
				wantActivity := "Reply received"
				if test.wantLatest == last {
					wantActivity = "Request failed"
				}
				if got.LatestRequestID != test.wantLatest || got.Name != test.wantName || got.LatestActivity != wantActivity {
					t.Errorf("got %q latest %s (%s), want %q latest %s (%s)", got.Name, got.LatestRequestID, got.LatestActivity, test.wantName, test.wantLatest, wantActivity)
				}
				name := "after restart"
				if _, err := service.RenameWorker(RenameInput{WorkerID: got.ID, Name: &name}); err != nil {
					t.Fatal(err)
				}
				for _, w := range restartService(t, dir).List().Workers {
					if w.ID == got.ID && w.Name != name {
						t.Errorf("rename lost to older record %q", w.Name)
					}
				}
			})
		}
	}
}

// storedOwner reads the conversation of the only worker, which List omits.
func storedOwner(service *Service) string {
	service.mu.Lock()
	defer service.mu.Unlock()
	return service.workers[0].worker.OwnerID
}

func TestRecoveryKeepsAConversationNameStoredWithTheQueuedRequest(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for i, r := range []struct {
		id, status, label string
		labelRevision     int64
	}{{"request_a", canceled, "Old name", 1}, {"request_b", queued, "New name", 2}, {"request_c", working, "Old name", 1}} {
		writeArchiveFixture(t, filepath.Join(dir, r.id+".json"), map[string]any{
			"worker": Worker{ID: "worker", Role: readOnly, LatestRequestID: "request_b"},
			"request": Request{Receipt: Receipt{WorkerID: "worker", RequestID: r.id}, Sender: Coordinator,
				Sequence: i + 1, Status: r.status},
			"worker_owner": "owner", "worker_owner_label": r.label, "worker_owner_label_set": true,
			"worker_owner_label_rev": r.labelRevision,
		})
	}
	service := restartService(t, dir)
	service.mu.Lock()
	defer service.mu.Unlock()
	if owner := service.workers[0].worker.WorkerOwner; owner.OwnerLabel != "New name" {
		t.Errorf("owner = %+v, want the newer name", owner)
	}
}

// The build before worker_revision writes records without it, also next to
// records that have it after a downgrade.
func TestRecoveryReadsRecordsOfTheBuildBeforeWorkerRevisions(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	type saved struct {
		id, owner, model, latest string
		revision, requests       int
		started, canceled        bool
	}
	for _, test := range []struct {
		name                         string
		records                      []saved
		wantLatest, wantOwner, model string
	}{
		{"requests added after a downgrade", []saved{
			{id: "request_a", owner: "first", model: initialModel, latest: "request_a", revision: 7, requests: 1, started: true},
			{id: "request_b", owner: "second", model: queuedModel, latest: "request_b", started: true},
		}, "request_b", "second", queuedModel},
		{"interrupt adopted the worker while the last request was queued", []saved{
			{id: "request_a", model: initialModel, latest: "request_a", started: true},
			{id: "request_b", model: initialModel, latest: "request_b"},
			{id: "request_c", owner: "second", model: initialModel, latest: "request_b", started: true},
		}, "request_b", "second", initialModel},
		{"worker claimed after the queued request was canceled", []saved{
			{id: "request_a", model: initialModel, latest: "request_a", started: true},
			{id: "request_b", owner: "second", model: initialModel, latest: "request_b", canceled: true},
			{id: "request_c", model: initialModel, latest: "request_b", started: true},
		}, "request_b", "second", initialModel},
		{"interrupt of another conversation ahead of the queued request", []saved{
			{id: "request_a", owner: "first", model: initialModel, latest: "request_a", started: true},
			{id: "request_b", owner: "first", model: initialModel, latest: "request_b"},
			{id: "request_c", owner: "first", model: initialModel, latest: "request_b", started: true},
			{id: "request_d", owner: "second", model: initialModel, latest: "request_b", started: true},
		}, "request_b", "second", initialModel},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			for i, r := range test.records {
				w := Worker{ID: "worker", Role: readOnly, LatestRequestID: r.latest}
				w.Model = r.model
				request := Request{Receipt: Receipt{WorkerID: "worker", RequestID: r.id}, Sender: Coordinator, Sequence: i + 1, Status: completed}
				if r.started {
					request.StartedAt = started.Add(time.Duration(i) * time.Minute)
				} else if r.canceled {
					request.Status = canceled
				} else {
					request.Status = queued
				}
				record := map[string]any{"worker": w, "request": request}
				if r.owner != "" {
					record["worker_owner"] = r.owner
				}
				if r.revision != 0 {
					record["worker_revision"], record["worker_requests"] = r.revision, r.requests
				}
				writeArchiveFixture(t, filepath.Join(dir, r.id+".json"), record)
			}
			// The second restart reads what the first one recorded.
			for range 2 {
				service := restartService(t, dir)
				got := onlyWorker(t, service)
				if owner := storedOwner(service); got.LatestRequestID != test.wantLatest || owner != test.wantOwner || got.Model != test.model {
					t.Errorf("latest = %s, owner = %q, model = %s; want %s, %q, %s",
						got.LatestRequestID, owner, got.Model, test.wantLatest, test.wantOwner, test.model)
				}
			}
		})
	}
}
