package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// slowStopBackend runs one request that keeps running after a cancel until
// the test releases it, like a runtime that takes its time to stop. It
// returns the partial reply it streamed so far.
type slowStopBackend struct {
	entered chan struct{}
	release chan struct{}
	// session is what Run returns; nil means a plain shutdownSession.
	session worker.Session
}

func (slowStopBackend) PreparesAtStart() bool { return false }

func (slowStopBackend) Open(context.Context, context.Context, worker.Descriptor, string, string) (worker.Session, worker.OpenInfo, error) {
	return nil, worker.OpenInfo{}, errors.New("the fixture opens sessions inside Run")
}

func (b slowStopBackend) Run(_ worker.Session, req worker.Request) (worker.Session, string, error) {
	req.PromptSent()
	close(b.entered)
	<-req.Cancel.Done()
	<-b.release
	if b.session != nil {
		return b.session, "Partial review.", nil
	}
	return shutdownSession{}, "Partial review.", nil
}

type cancelFixture struct {
	t        *testing.T
	service  *Service
	stateDir string
	receipt  Receipt
	release  func()
	// shutdown stops the service as a shutdown does.
	shutdown context.CancelFunc
}

func startCancelFixture(t *testing.T, owner WorkerOwner) *cancelFixture {
	return startCancelFixtureWithOptions(t, StartInput{Task: "Review the code.", WorkerOwner: owner})
}

func startCancelFixtureWithOptions(t *testing.T, input StartInput) *cancelFixture {
	return startCancelFixtureWithSession(t, input, nil)
}

func startCancelFixtureWithSession(t *testing.T, input StartInput, session worker.Session) *cancelFixture {
	t.Helper()
	backend := slowStopBackend{entered: make(chan struct{}), release: make(chan struct{}), session: session}
	return startFixtureWithBackend(t, input, backend, backend.entered, backend.release)
}

// startFixtureWithBackend starts a worker whose only backend is the given one
// and waits until its first request entered it. release lets the backend
// finish.
func startFixtureWithBackend(t *testing.T, input StartInput, backend worker.Backend, entered <-chan struct{}, release chan struct{}) *cancelFixture {
	t.Helper()
	stateDir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	service, err := NewService(ctx, stateDir, "", "")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	service.backends.Register(worker.Runtime(RuntimeOpenCode), backend)
	f := &cancelFixture{t: t, service: service, stateDir: stateDir, shutdown: cancel, release: sync.OnceFunc(func() { close(release) })}
	t.Cleanup(func() {
		f.release()
		cancel()
		service.WaitForShutdown()
	})

	input.Repository = initStartupTestRepository(t)
	input.Runtime = RuntimeOpenCode
	f.receipt, err = service.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(25 * time.Second):
		status, err := service.Status(f.receipt.RequestID)
		t.Fatalf("the request did not reach the backend: %s (%s), %v", status.Status, status.Error, err)
	}

	return f
}

// finish lets the backend stop and waits for the request's result.
func (f *cancelFixture) finish() RequestStatus {
	f.t.Helper()
	f.release()
	if _, err := f.service.Wait(f.t.Context(), f.receipt.RequestID); err != nil {
		f.t.Fatal(err)
	}
	status, err := f.service.Status(f.receipt.RequestID)
	if err != nil {
		f.t.Fatal(err)
	}
	return status
}

func (f *cancelFixture) recorded() Request {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.stateDir, f.receipt.RequestID+".json"))
	if err != nil {
		f.t.Fatal(err)
	}
	var record historyRecord
	if err := json.Unmarshal(data, &record); err != nil {
		f.t.Fatal(err)
	}
	return record.Request
}

func TestCancelRecordsItsSourceWhenTheServiceAcceptsIt(t *testing.T) {
	t.Parallel()
	owner := WorkerOwner{OwnerID: "conversation-1", OwnerLabel: "better-orchestrator · claude"}
	for _, tc := range []struct {
		name   string
		cancel func(*Service, string) (CancelResult, error)
		want   CancelSource
	}{
		{"tui", func(s *Service, id string) (CancelResult, error) { return s.Cancel(id, CancelOptions{}) },
			CancelSource{Source: CancelFromTUI, Action: "cancel"}},
		{"coordinator", func(s *Service, id string) (CancelResult, error) {
			return s.CancelOwnedWorker(id, owner, CancelOptions{})
		},
			CancelSource{Source: CancelFromCoordinator, Action: "cancel", OwnerID: owner.OwnerID, OwnerLabel: owner.OwnerLabel}},
		{"private session", func(s *Service, id string) (CancelResult, error) { return s.CancelSessionWorker(id, CancelOptions{}) },
			CancelSource{Source: CancelFromCoordinator, Action: "cancel"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := startCancelFixture(t, owner)
			if _, err := tc.cancel(f.service, f.receipt.WorkerID); err != nil {
				t.Fatal(err)
			}

			// Recorded while the runtime still stops, so a restart keeps it.
			recorded := f.recorded()
			if recorded.Status != canceling || recorded.CanceledBy == nil || !sameCancelSource(*recorded.CanceledBy, tc.want) {
				t.Fatalf("recorded request = %s, canceled by %+v; want canceling by %+v", recorded.Status, recorded.CanceledBy, tc.want)
			}

			status := f.finish()
			if status.Status != canceled || status.Reply != "Partial review." || !sameCancelSource(*status.CanceledBy, tc.want) {
				t.Fatalf("status = %s, reply %q, canceled by %+v", status.Status, status.Reply, status.CanceledBy)
			}
			result := status.CoordinatorResult(false)
			if !result.Incomplete || result.CanceledBy == nil || result.CanceledBy.Source != tc.want.Source ||
				result.CanceledBy.OwnerID != "" || result.CanceledBy.OwnerLabel != tc.want.OwnerLabel {
				t.Fatalf("coordinator result = incomplete %v, canceled by %+v; want the source without the owner ID", result.Incomplete, result.CanceledBy)
			}
		})
	}
}

func sameCancelSource(got, want CancelSource) bool {
	if got.At.IsZero() {
		return false
	}
	got.At = time.Time{}
	return got == want
}

func TestCancelKeepsTheFirstSource(t *testing.T) {
	t.Parallel()
	f := startCancelFixture(t, WorkerOwner{OwnerID: "conversation-1"})
	if _, err := f.service.CancelOwnedWorker(f.receipt.WorkerID, WorkerOwner{OwnerID: "conversation-1"}, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Cancel(f.receipt.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}

	if status := f.finish(); status.CanceledBy.Source != CancelFromCoordinator {
		t.Fatalf("canceled by %+v, want the coordinating agent that canceled first", status.CanceledBy)
	}
}

func TestCoordinatorCloseRecordsItsOwnerLabel(t *testing.T) {
	t.Parallel()
	owner := WorkerOwner{OwnerID: "conversation-1", OwnerLabel: "api · claude"}
	source := closeCancelSource(&workerRun{worker: Worker{WorkerOwner: owner}}, closer{actor: Coordinator, ownerID: owner.OwnerID})
	if source.Source != CancelFromCoordinator || source.Action != closeAction || source.OwnerID != owner.OwnerID || source.OwnerLabel != owner.OwnerLabel {
		t.Fatalf("close source = %+v, want the coordinator with its owner label", source)
	}
}

func TestReviewersOfACanceledWriterRecordWhy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ writerStatus, reason string }{{canceled, "writer canceled"}, {failed, "writer failed"}} {
		reviewer := &workerRun{active: &requestRun{cancelContext: context.Background(), cancel: func() {}}}
		ctx, cancel := context.WithCancel(context.Background())
		reviewer.active.cancelContext, reviewer.active.cancel = ctx, cancel

		cancelUnlaunchedReviewers([]*workerRun{reviewer}, tc.writerStatus)
		source := reviewer.active.request.CanceledBy
		if ctx.Err() == nil || source == nil || source.Source != CancelFromService || source.Reason != tc.reason {
			t.Errorf("writer %s: reviewer canceled %v by %+v, want reason %q", tc.writerStatus, ctx.Err() != nil, source, tc.reason)
		}
	}
}

func TestUserCloseRecordsTheTUIAsCancelSource(t *testing.T) {
	t.Parallel()
	f := startCancelFixture(t, WorkerOwner{})
	closed := make(chan error, 1)
	go func() { closed <- f.service.CloseWorker(t.Context(), f.receipt.WorkerID) }()

	deadline := time.Now().Add(5 * time.Second)
	for f.recorded().CanceledBy == nil && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	f.release()
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	status, err := f.service.Status(f.receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if status.CanceledBy == nil || status.CanceledBy.Source != CancelFromTUI || status.CanceledBy.Action != "close" {
		t.Fatalf("canceled by %+v, want a close from the TUI", status.CanceledBy)
	}
}

// A coordinating agent cannot cancel another conversation's worker. An
// unowned worker, for example one an older CLI started, is anyone's to cancel.
func TestCoordinatorCancelIsLimitedToItsOwnWorkers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		workerOwner   string
		callerOwner   string
		refusedReason string
	}{
		{"own worker", "conversation-1", "conversation-1", ""},
		{"worker of another conversation", "conversation-1", "conversation-2", "worker belongs to another conversation"},
		{"unowned worker", "", "conversation-1", ""},
		{"caller without conversation, unowned worker", "", "", ""},
		{"caller without conversation, owned worker", "conversation-1", "", "worker belongs to a conversation; cancel it from that conversation or in the TUI"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := startCancelFixture(t, WorkerOwner{OwnerID: tc.workerOwner})
			result, err := f.service.CancelOwnedWorker(f.receipt.WorkerID, WorkerOwner{OwnerID: tc.callerOwner}, CancelOptions{})
			if tc.refusedReason == "" {
				if err != nil || len(result.RequestIDs) != 1 {
					t.Fatalf("cancel = %+v, %v; want the active request canceled", result, err)
				}
				if status := f.finish(); status.CanceledBy == nil || status.CanceledBy.Source != CancelFromCoordinator || status.CanceledBy.OwnerID != tc.callerOwner {
					t.Fatalf("canceled by %+v, want the calling coordinator", status.CanceledBy)
				}
				return
			}

			if !errors.Is(err, ErrWorkerCancelRefused) || !strings.Contains(err.Error(), tc.refusedReason) {
				t.Fatalf("cancel returned %v, want %q", err, tc.refusedReason)
			}
			if status, _ := f.service.Status(f.receipt.RequestID); status.Status != working || status.CanceledBy != nil {
				t.Fatalf("refused cancel changed the request: %s, %+v", status.Status, status.CanceledBy)
			}
			// The user may still cancel it in the TUI.
			if _, err := f.service.Cancel(f.receipt.WorkerID, CancelOptions{}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRequestFilesWithoutCancelSourceShowItAsUnknown(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	request := Request{Receipt: Receipt{WorkerID: "worker", RequestID: "request_old"}, Status: canceled, Reply: "Partial reply",
		Error: "unable to confirm termination of worker background terminals: operation not permitted"}
	writeArchiveFixture(t, filepath.Join(dir, "request_old.json"), historyRecord{Worker: Worker{ID: "worker", Role: readOnly, Status: ready}, Request: request})
	service := restartService(t, dir)

	status, err := service.Status("request_old")
	if err != nil {
		t.Fatal(err)
	}
	result := status.CoordinatorResult(false)
	if result.CanceledBy == nil || result.CanceledBy.Source != CancelSourceUnknown || !result.Incomplete || result.Reply != "Partial reply" {
		t.Fatalf("old canceled request = canceled by %+v, incomplete %v, reply %q", result.CanceledBy, result.Incomplete, result.Reply)
	}
	if summary := status.CancelSummary(); summary != "canceled by an unknown source" {
		t.Fatalf("summary = %q", summary)
	}
}

func TestCancelSummaryNamesTheSource(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		source CancelSource
		want   string
	}{
		{CancelSource{Source: CancelFromTUI, Action: "cancel"}, "canceled in the TUI"},
		{CancelSource{Source: CancelFromTUI, Action: "close"}, "canceled in the TUI by closing the worker"},
		{CancelSource{Source: CancelFromCoordinator, Action: "cancel", OwnerLabel: "repo · claude"}, "canceled by the coordinating agent repo · claude"},
		{CancelSource{Source: CancelFromCoordinator, Action: "cancel"}, "canceled by the coordinating agent"},
		{CancelSource{Source: CancelFromService, Reason: "review timeout"}, "canceled by the service: review timeout"},
	} {
		request := Request{Status: canceled, CanceledBy: &tc.source}
		if got := request.CancelSummary(); got != tc.want {
			t.Errorf("%+v: summary = %q, want %q", tc.source, got, tc.want)
		}
	}
	if got := (Request{Status: completed}).CancelSummary(); got != "" {
		t.Errorf("completed request summary = %q", got)
	}
}

func TestQueuedCancellationRecordsWhenTheRequestEndedWithoutStarting(t *testing.T) {
	t.Parallel()
	f := startCancelFixture(t, WorkerOwner{})
	second, err := f.service.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Next"}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Cancel(f.receipt.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	got, err := f.service.Wait(t.Context(), second.RequestID)
	if err != nil || got.Status != canceled || got.CanceledBy == nil || !got.StartedAt.IsZero() || got.FinishedAt.Before(got.CanceledBy.At) {
		t.Fatalf("queued request = %s, started %v, finished %v, canceled by %+v, error %v", got.Status, got.StartedAt, got.FinishedAt, got.CanceledBy, err)
	}
}
