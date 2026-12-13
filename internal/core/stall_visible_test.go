package core

import (
	"context"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// listedSilence is the model_silence the worker list shows for the fixture's
// worker.
func (f *silenceFixture) listedSilence() *ModelSilence {
	for _, listed := range f.service.ListWorkers(stallOwner, false).Workers {
		if listed.ID == f.receipt.WorkerID {
			return listed.ModelSilence
		}
	}
	return nil
}

func TestWorkerListShowsTheSilenceOfAWorkingRequestBelowItsStallLimit(t *testing.T) {
	f := startStallFixture(t, time.Hour, silenceThreshold)
	f.do(func(req worker.Request) { req.PromptSent() })

	deadline := time.Now().Add(5 * time.Second)
	for f.listedSilence() == nil && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	silence := f.listedSilence()
	if silence == nil || silence.Message == "" {
		t.Fatalf("list_workers shows no silence: %+v", silence)
	}
	if f.listedStall() != nil {
		t.Fatal("the request stalled below its limit")
	}
	if snapshot := f.service.Snapshot(); snapshot.Workers[0].ModelSilence == nil {
		t.Fatal("the TUI snapshot shows no silence")
	}

	f.do(func(req worker.Request) { req.ObserveEvent() })
	if silence := f.listedSilence(); silence != nil {
		t.Fatalf("the silence stays after an event: %+v", silence)
	}
	f.end()
}

// secondStallWorker starts another worker of the conversation on the OpenCode
// runtime, which the fixture drives with a backend of its own.
func (f *silenceFixture) secondStallWorker() *silenceFixture {
	f.t.Helper()
	// The first worker's start looks its backend up in the registry; it is
	// done once its request reaches the backend.
	f.do(func(worker.Request) {})
	backend := silenceBackend{script: make(chan func(worker.Request))}
	f.service.backends.Register(worker.Runtime(RuntimeOpenCode), backend)
	second := &silenceFixture{t: f.t, service: f.service, script: backend.script}
	f.t.Cleanup(second.end)

	receipt, err := f.service.Start(StartInput{Repository: initStartupTestRepository(f.t), Runtime: RuntimeOpenCode, Task: "Review the tests.",
		WorkerOwner: WorkerOwner{OwnerID: stallOwner}})
	if err != nil {
		f.t.Fatal(err)
	}
	second.receipt = receipt

	return second
}

func (f *silenceFixture) waitIDs(ctx context.Context, stall *time.Duration, ack string, others ...*silenceFixture) (RequestStatus, error) {
	ids := []string{f.receipt.RequestID}
	for _, other := range others {
		ids = append(ids, other.receipt.RequestID)
	}
	return f.service.WaitRequests(ctx, ids, stallOwner, false, WaitOptions{Stalls: true, Stall: stall, Ack: ack})
}

func TestWaitOnSeveralRequestsListsTheOtherStalledOnesAlongsideTheFirst(t *testing.T) {
	f := startStallFixture(t, stallLimit, 0)
	second := f.secondStallWorker()
	f.do(func(req worker.Request) { req.PromptSent() })
	second.do(func(req worker.Request) { req.PromptSent() })
	f.waitForStall(true)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if status, _ := f.service.Status(second.receipt.RequestID); status.Stalled != nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	status, err := f.waitIDs(t.Context(), nil, "", second)
	if err != nil || status.Stalled == nil || status.RequestID != f.receipt.RequestID {
		t.Fatalf("wait = %q %+v, %v; want the first request as main result", status.RequestID, status.Stalled, err)
	}
	if len(status.AlsoStalled) != 1 || status.AlsoStalled[0].RequestID != second.receipt.RequestID ||
		status.AlsoStalled[0].WorkerID != second.receipt.WorkerID || status.AlsoStalled[0].Since.IsZero() {
		t.Fatalf("also_stalled = %+v, want the second request", status.AlsoStalled)
	}

	// The return's ack confirms both episodes: the next wait blocks.
	ctx, cancel := context.WithTimeout(t.Context(), 4*stallLimit)
	defer cancel()
	if status, err := f.waitIDs(ctx, nil, status.AckID, second); err == nil {
		t.Fatalf("a later wait returned %q again with %+v", status.RequestID, status.AlsoStalled)
	}

	// The second recovers and stalls anew: it is returned again, as main result.
	second.do(func(req worker.Request) { req.ObserveEvent() })
	status, err = f.waitIDs(t.Context(), nil, "", second)
	if err != nil || status.RequestID != second.receipt.RequestID || status.Stalled == nil || len(status.AlsoStalled) != 0 {
		t.Fatalf("wait after the second's new stall = %q %+v also %+v, %v", status.RequestID, status.Stalled, status.AlsoStalled, err)
	}
	f.end()
	second.end()
}

func TestWaitOnSeveralRequestsWithoutOtherStallsHasNoAlsoStalled(t *testing.T) {
	f := startStallFixture(t, stallLimit, 0)
	second := f.secondStallWorker()
	f.do(func(req worker.Request) { req.PromptSent() })
	second.do(func(req worker.Request) { req.PromptSent() })
	f.waitForStall(true)
	// The second keeps talking, so it never stalls.
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(stallLimit / 4):
				select {
				case second.script <- func(req worker.Request) { req.ObserveEvent() }:
				case <-stop:
					return
				}
			}
		}
	}()

	status, err := f.waitIDs(t.Context(), nil, "", second)
	if err != nil || status.Stalled == nil || status.AlsoStalled != nil {
		t.Fatalf("wait = %+v also %+v, %v", status.Stalled, status.AlsoStalled, err)
	}
	f.end()
	second.end()
}
