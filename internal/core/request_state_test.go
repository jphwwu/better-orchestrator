package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestFailedWorkerSaveKeepsThePreviousOwner(t *testing.T) {
	t.Parallel()
	state := newRequestState(t.TempDir())
	run := &workerRun{worker: Worker{ID: "worker", Role: readOnly, LatestRequestID: "request_first", RequestIDs: []string{"request_first"}}}
	state.workers = append(state.workers, run)
	state.indexRequestLocked(&requestRun{request: Request{
		Receipt: Receipt{RequestID: "request_first", WorkerID: "worker"}, Sequence: 1, Sender: Coordinator, Status: completed,
	}})
	owner := run.worker
	owner.OwnerID = "original"
	if err := state.saveWorker(run, owner); err != nil {
		t.Fatal(err)
	}
	defer blockStateWrites(&state)()
	owner.OwnerID = "replacement"
	if err := state.saveWorker(run, owner); err == nil {
		t.Fatal("worker save succeeded without a state directory")
	}
	if run.worker.OwnerID != "original" {
		t.Fatalf("failed save transferred the worker to %q", run.worker.OwnerID)
	}
}

// Point the state at a missing directory for one transition. The previous
// records stay readable for a simulated restart.
func blockStateWrites(state *requestState) func() {
	dir := state.stateDir
	state.stateDir = filepath.Join(dir, "missing")
	return func() { state.stateDir = dir }
}

func TestFailedCleanupSaveKeepsTheFailedStartsOwnedSession(t *testing.T) {
	t.Parallel()
	state := newRequestState(t.TempDir())
	w := Worker{ID: "worker", Role: readOnly, StartupFailed: true, LatestRequestID: "request_first", NativeSessionID: "original"}
	state.failedStarts = map[string]Worker{w.ID: w}
	state.indexRequestLocked(&requestRun{request: Request{
		Receipt: Receipt{RequestID: w.LatestRequestID, WorkerID: w.ID}, Sequence: 1, Sender: Coordinator, Status: failed,
	}})
	defer blockStateWrites(&state)()
	w.NativeSessionID = ""
	if err := state.saveFailedStart(w); err == nil {
		t.Fatal("cleanup save succeeded without a state directory")
	}
	if got := state.failedStarts[w.ID].NativeSessionID; got != "original" {
		t.Fatalf("failed save left session %q, want original", got)
	}
}

func stateRequest(id string, sequence int) *requestRun {
	return &requestRun{request: Request{
		Receipt: Receipt{RequestID: "request_" + id, WorkerID: "worker"}, Sequence: sequence, Sender: Coordinator, Status: queued,
	}, done: make(chan struct{})}
}

// Fixtures without a runtime loop still need both records before the
// first question, approval or delivery checkpoints the request alone.
func addFixtureRequest(t *testing.T, s *Service, run *workerRun, request *requestRun) {
	t.Helper()
	r := &request.request
	r.Sequence = len(run.worker.RequestIDs) + 1
	r.Sender = Coordinator
	run.worker.RequestIDs = append(run.worker.RequestIDs, r.RequestID)
	run.worker.LatestRequestID = r.RequestID
	if err := s.writeRecord(run.worker, *r); err != nil {
		t.Fatal(err)
	}
	s.indexRequestLocked(request)
}

func TestFailedAdmissionDoesNotPublishWorkerOrReceipt(t *testing.T) {
	t.Parallel()
	state := newRequestState(t.TempDir())
	run := &workerRun{worker: Worker{ID: "worker", Role: readOnly, StartupPending: true}}
	first := stateRequest("first", 1)
	first.request.submission = &submission{ID: "start"}
	defer blockStateWrites(&state)()
	if err := state.admitWorker(run, first); err == nil {
		t.Fatal("admission succeeded without a state directory")
	}
	if len(state.workers)+len(state.requests)+len(state.submissions) != 0 || run.active != nil || run.worker.LatestRequestID != "" {
		t.Fatal("failed admission published a worker or receipt")
	}
}

func TestCheckpointWaitsForTheWorkerRecordOfACommittedAdmission(t *testing.T) {
	t.Parallel()
	state := newRequestState(t.TempDir())
	run := &workerRun{worker: Worker{ID: "worker", Role: readOnly, StartupPending: true}}
	first := stateRequest("first", 1)
	// Block only the final worker rename, after the batch commit and
	// the publication of the request. The worker stays in .history-pending.
	path := filepath.Join(state.stateDir, workerFilename(run.worker.ID))
	state.afterHistoryWrite = func() {
		if _, err := os.Stat(filepath.Join(state.stateDir, "request_first.json")); err == nil {
			state.afterHistoryWrite = nil
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := state.admitWorker(run, first); err != nil {
		t.Fatal(err)
	}
	first.request.Reply = "partial"
	if err := state.checkpoint(&first.request); err == nil {
		t.Fatal("checkpoint bypassed a pending worker record")
	}
	after := reopenState(t, &state)
	if !after.failedStarts["worker"].StartupPending || after.requests["request_first"].request.Reply != "" {
		t.Fatal("the committed pair was not readable or the failed checkpoint was published")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := state.checkpoint(&first.request); err != nil {
		t.Fatal(err)
	}
	after = reopenState(t, &state)
	if !after.failedStarts["worker"].StartupPending || after.requests["request_first"].request.Reply != "partial" {
		t.Fatal("the next checkpoint lost the admission or reply")
	}
}

func admittedWorker(t *testing.T) (*requestState, *workerRun) {
	t.Helper()
	state := newRequestState(t.TempDir())
	run := &workerRun{worker: Worker{ID: "worker", Role: readOnly, Status: queued, StartupPending: true}}
	if err := state.admitWorker(run, stateRequest("first", 1)); err != nil {
		t.Fatal(err)
	}
	return &state, run
}

func TestFailedStartKeepsTheWorkerInProvisioning(t *testing.T) {
	t.Parallel()
	state, run := admittedWorker(t)
	first := run.active
	restore := blockStateWrites(state)
	if err := state.startRequest(run, run.worker, first); err == nil {
		t.Fatal("start succeeded without a state directory")
	}
	if !run.worker.StartupPending || run.worker.Status != queued || first.request.Status != queued || !first.request.StartedAt.IsZero() {
		t.Fatal("failed start marked the request as running")
	}
	restore()
	if err := state.startRequest(run, run.worker, first); err != nil {
		t.Fatal(err)
	}
	if run.worker.StartupPending || run.worker.Status != working || first.request.Status != working || first.request.StartedAt.IsZero() {
		t.Fatal("retry did not start the request")
	}
}

func TestFailedFollowUpKeepsOwnerQueueAndReceipts(t *testing.T) {
	t.Parallel()
	state, run := admittedWorker(t)
	if err := state.startRequest(run, run.worker, run.active); err != nil {
		t.Fatal(err)
	}
	second := stateRequest("second", 2)
	next := run.worker
	next.OwnerID = "another"
	restore := blockStateWrites(state)
	if _, err := state.acceptRequest(run, next, second, false); err == nil {
		t.Fatal("queue succeeded without a state directory")
	}
	if len(run.queue) != 0 || run.worker.OwnerID != "" || run.worker.LatestRequestID != "request_first" || len(run.worker.RequestIDs) != 1 || state.requests["request_second"] != nil {
		t.Fatal("failed follow-up changed the worker or published a receipt")
	}
	restore()
	if _, err := state.acceptRequest(run, next, second, false); err != nil {
		t.Fatal(err)
	}
	first := run.active
	if err := state.endRequest(run, first, run.ending(first, completed, nil)); err != nil {
		t.Fatal(err)
	}
	defer blockStateWrites(state)()
	if err := state.startRequest(run, run.worker, second); err == nil {
		t.Fatal("queued start succeeded without a state directory")
	}
	if run.active != nil || len(run.queue) != 1 || run.queue[0] != second || second.request.Status != queued || !second.request.StartedAt.IsZero() {
		t.Fatal("failed start consumed the queued request")
	}
}

func TestInterruptedEndKeepsTheTimeOfTheCrashUnknown(t *testing.T) {
	t.Parallel()
	state, run := admittedWorker(t)
	first, second := run.active, stateRequest("second", 2)
	if err := state.startRequest(run, run.worker, first); err != nil {
		t.Fatal(err)
	}
	if _, err := state.acceptRequest(run, run.worker, second, false); err != nil {
		t.Fatal(err)
	}
	for _, pending := range []*requestRun{first, second} {
		end := run.ending(pending, interrupted, nil)
		if !end.request.FinishedAt.IsZero() || !end.request.StartedAt.Equal(pending.request.StartedAt) {
			t.Errorf("%s request ended with times %v to %v", pending.request.Status, end.request.StartedAt, end.request.FinishedAt)
		}
	}
}

func TestFailedEndDoesNotPublishTheOutcome(t *testing.T) {
	t.Parallel()
	state, run := admittedWorker(t)
	first := run.active
	if err := state.startRequest(run, run.worker, first); err != nil {
		t.Fatal(err)
	}
	first.request.thinking = []ThinkingBlock{{Text: "partial"}}
	first.request.ToolGroups = []ToolGroup{{Status: toolRunning}}
	defer blockStateWrites(state)()
	end := run.ending(first, canceled, &CancelSource{Source: CancelFromTUI})
	if err := state.endRequest(run, first, end); err == nil {
		t.Fatal("end succeeded without a state directory")
	}
	r := first.request
	if run.active != first || run.worker.Status != working || r.Status != working || !r.FinishedAt.IsZero() || r.CanceledBy != nil || !r.thinking[0].FinishedAt.IsZero() || r.ToolGroups[0].Status != toolRunning {
		t.Fatal("failed end leaked a partial outcome")
	}
}

func TestFailedStartupOutcomeLeavesAdmissionIntact(t *testing.T) {
	t.Parallel()
	state, run := admittedWorker(t)
	first := run.active
	defer blockStateWrites(state)()
	if err := state.endRequest(run, first, run.ending(first, failed, nil)); err == nil {
		t.Fatal("startup failure saved without a state directory")
	}
	if len(state.workers) != 1 || len(state.failedStarts) != 0 || !run.worker.StartupPending || run.active != first || first.request.Status != queued {
		t.Fatal("failed save moved the worker out of provisioning")
	}
}

func TestWaitReturnsTheSaveErrorWhenTheResultCannotBeRecorded(t *testing.T) {
	t.Parallel()
	state, run := admittedWorker(t)
	first := run.active
	if err := state.startRequest(run, run.worker, first); err != nil {
		t.Fatal(err)
	}
	s := &Service{context: t.Context(), requestState: *state}
	defer blockStateWrites(&s.requestState)()
	end := run.ending(first, completed, nil)
	end.request.Reply = "Done"
	if err := s.finishRequestLocked(run, first, end, nil); err == nil {
		t.Fatal("expected a save error")
	}
	got, err := s.Wait(t.Context(), first.request.RequestID)
	if err != nil || got.Status != failed || got.Reply != "Done" || !strings.Contains(got.Error, "record result") || run.active != nil {
		t.Fatalf("wait = %s, reply %q, error %q, %v", got.Status, got.Reply, got.Error, err)
	}
}

func TestFailedRequestSaveDoesNotDeliverTheReply(t *testing.T) {
	t.Parallel()
	state, run := admittedWorker(t)
	first := run.active
	if err := state.startRequest(run, run.worker, first); err != nil {
		t.Fatal(err)
	}
	if err := state.endRequest(run, first, run.ending(first, completed, nil)); err != nil {
		t.Fatal(err)
	}
	next := first.request
	next.delivered = true
	defer blockStateWrites(state)()
	if err := state.saveRequest(&first.request, next); err == nil || first.request.delivered {
		t.Fatalf("failed delivery = %v, error %v", first.request.delivered, err)
	}
}

func TestFailedCheckpointKeepsTheLivePartialReply(t *testing.T) {
	t.Parallel()
	state, run := admittedWorker(t)
	first := run.active
	if err := state.startRequest(run, run.worker, first); err != nil {
		t.Fatal(err)
	}
	first.request.Reply = "Partial"
	defer blockStateWrites(state)()
	if err := state.checkpoint(&first.request); err == nil || first.request.Reply != "Partial" {
		t.Fatalf("partial reply = %q, error %v", first.request.Reply, err)
	}
}

func TestProgressSavesRuntimeObservationsBeforeTheRequestEnds(t *testing.T) {
	t.Parallel()
	state, run := admittedWorker(t)
	s := newService(t.Context(), state.stateDir, "", "")
	s.requestState = *state
	request := run.active
	request.cancelContext = t.Context()
	run.startupDone = make(chan struct{})
	session := &copilotSession{billing: worker.BillingAPI}
	info := worker.OpenInfo{Provider: "initial", Model: "first"}
	if err := s.activateStart(t.Context(), run, run.worker, request, session, info); err != nil {
		t.Fatal(err)
	}
	check := func(provider, model string, billing worker.BillingMode) {
		t.Helper()
		waitUntil(t, "progress save", func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			return request.progressTimer == nil
		})
		after := reopenState(t, &s.requestState)
		w := after.workers[0].worker
		if w.Provider != provider || w.EffectiveModel != model || w.BillingMode != billing {
			t.Errorf("on disk = %q, %q, %q, want %q, %q, %q", w.Provider, w.EffectiveModel, w.BillingMode, provider, model, billing)
		}
		if r := after.requests[request.request.RequestID].request; r.Status != working {
			t.Fatalf("request already ended: %s", r.Status)
		}
	}
	check("initial", "first", worker.BillingAPI)
	req, _ := s.backendRequest(run, request, state.stateDir)
	req.ObserveModel("second")
	check("initial", "second", worker.BillingAPI)
	req.ObserveProvider("next", "third")
	check("next", "third", worker.BillingAPI)
	req.ObserveAccess("final", "fourth", worker.Access{BillingMode: worker.BillingChatGPT})
	check("final", "fourth", worker.BillingChatGPT)
}

// Read only the committed files, with no service, runtime or cleanup.
func reopenState(t *testing.T, before *requestState) *requestState {
	t.Helper()
	after := newRequestState(before.stateDir)
	if skipped, err := after.readHistoryRecords(); err != nil || len(skipped) != 0 {
		t.Fatalf("reload: %v, skipped %v", err, skipped)
	}
	return &after
}

func TestCrashAfterInterruptAdmissionBeforeCancelKeepsQueueAndOwner(t *testing.T) {
	t.Parallel()
	state, run := admittedWorker(t)
	first := run.active
	if err := state.startRequest(run, run.worker, first); err != nil {
		t.Fatal(err)
	}
	last := stateRequest("last", 2)
	if _, err := state.acceptRequest(run, run.worker, last, false); err != nil {
		t.Fatal(err)
	}
	urgent := stateRequest("urgent", 3)
	urgent.request.InterruptedRequestID = first.request.RequestID
	w := run.worker
	w.OwnerID = "new-owner"
	if _, err := state.acceptRequest(run, w, urgent, true); err != nil {
		t.Fatal(err)
	}
	after := reopenState(t, state)
	got := after.workers[0].worker
	if got.LatestRequestID != "request_last" || got.OwnerID != "new-owner" || len(got.RequestIDs) != 3 {
		t.Fatalf("worker after crash = %+v", got)
	}
	if after.requests["request_first"].request.Status != working || after.requests["request_urgent"].request.Status != queued {
		t.Fatal("restart lost a receipt or invented a cancellation")
	}
}

func TestCrashBetweenQueuedCancellationsKeepsOnlyTheSavedOutcome(t *testing.T) {
	t.Parallel()
	state, run := admittedWorker(t)
	if err := state.startRequest(run, run.worker, run.active); err != nil {
		t.Fatal(err)
	}
	second, third := stateRequest("second", 2), stateRequest("third", 3)
	for _, next := range []*requestRun{second, third} {
		if _, err := state.acceptRequest(run, run.worker, next, false); err != nil {
			t.Fatal(err)
		}
	}
	source := &CancelSource{Source: CancelFromTUI}
	if err := state.endRequest(run, second, run.ending(second, canceled, source)); err != nil {
		t.Fatal(err)
	}
	restore := blockStateWrites(state)
	if err := state.endRequest(run, third, run.ending(third, canceled, source)); err == nil {
		t.Fatal("second cancellation unexpectedly saved")
	}
	if len(run.queue) != 1 || run.queue[0] != third || third.request.Status != queued {
		t.Fatal("failed save consumed the queue")
	}
	restore()
	after := reopenState(t, state)
	saved := after.requests["request_second"].request
	if saved.Status != canceled || saved.FinishedAt.IsZero() || !saved.StartedAt.IsZero() || saved.CanceledBy == nil || after.requests["request_third"].request.Status != queued {
		t.Fatal("recovered more or less than the first cancellation")
	}
}

func TestCrashAfterWorkerChangeBeforeLateDeliveryKeepsTheNewestRevision(t *testing.T) {
	t.Parallel()
	state, run := admittedWorker(t)
	first := run.active
	if err := state.startRequest(run, run.worker, first); err != nil {
		t.Fatal(err)
	}
	second := stateRequest("second", 2)
	if _, err := state.acceptRequest(run, run.worker, second, false); err != nil {
		t.Fatal(err)
	}
	if err := state.endRequest(run, first, run.ending(first, completed, nil)); err != nil {
		t.Fatal(err)
	}
	// The first request's end is the newest save. Reload, then change
	// only the worker while its latest request is still queued.
	state = reopenState(t, state)
	run = state.workers[0]
	w := run.worker
	w.Name, w.Model = "Renamed", "new-model"
	if err := state.saveWorker(run, w); err != nil {
		t.Fatal(err)
	}
	state = reopenState(t, state)
	r := state.requests["request_first"]
	if r.request.delivered || state.workers[0].worker.Name != "Renamed" {
		t.Fatal("rename lost or old result already delivered")
	}
	next := r.request
	next.delivered = true
	if err := state.saveRequest(&r.request, next); err != nil {
		t.Fatal(err)
	}
	after := reopenState(t, state)
	got := after.workers[0].worker
	if got.Name != "Renamed" || got.Model != "new-model" || got.LatestRequestID != "request_second" || !after.requests["request_first"].request.delivered {
		t.Fatalf("late delivery lost worker state: %+v", got)
	}
}
