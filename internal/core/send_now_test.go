package core

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// nowBackend runs requests like interruptBackend and, unless unsupported is
// set, takes messages into the running turn: each one goes to steered.
type nowBackend struct {
	interruptBackend
	unsupported string
	steered     chan string
}

func (b nowBackend) Run(session worker.Session, req worker.Request) (worker.Session, string, error) {
	if b.unsupported != "" {
		req.Steering.Unsupported(b.unsupported)
	} else {
		detach := req.Steering.Attach(func(_ context.Context, text string) error {
			b.steered <- text
			return nil
		})
		defer detach()
	}
	return b.interruptBackend.Run(session, req)
}

// startNowFixture starts a writer on a backend that takes messages into the
// running turn, or says why it cannot, and waits until the first request runs.
func startNowFixture(t *testing.T, unsupported string) (*interruptFixture, nowBackend) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	ctx, stop := context.WithCancel(t.Context())
	service, err := NewService(ctx, t.TempDir(), "", "")
	if err != nil {
		stop()
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(); service.WaitForShutdown() })
	backend := nowBackend{interruptBackend: newInterruptBackend(t, ""), unsupported: unsupported, steered: make(chan string, 8)}
	service.backends.Register(worker.Codex, backend)
	f := &interruptFixture{T: t, Service: service, backend: backend.interruptBackend, owner: WorkerOwner{OwnerID: "owner", OwnerLabel: "Send now project"}}
	input := StartInput{Repository: initStartupTestRepository(t), Role: writing, WorkerOwner: f.owner, Task: "First task"}
	if f.receipt, err = service.Start(input); err != nil {
		t.Fatal(err)
	}
	f.checkout = f.run().request.Checkout
	return f, backend
}

func (f *interruptFixture) submitNow(task, submissionID string) (Receipt, error) {
	f.Helper()
	return f.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: task, Delivery: DeliveryNow, SubmissionID: submissionID, WorkerOwner: f.owner}, Coordinator)
}

func TestSendNowGoesIntoTheRunningTurnAsAStepOfTheRequest(t *testing.T) {
	f, backend := startNowFixture(t, "")
	waiting := f.submit("Queued message", "")

	receipt, err := f.submitNow("Use the second approach.", "now-1")
	if err != nil {
		t.Fatal(err)
	}

	if receipt.RequestID != f.receipt.RequestID || !receipt.SentIntoRunningRequest || receipt.WorkerID != f.receipt.WorkerID {
		t.Fatalf("receipt = %+v, want the running request %s", receipt, f.receipt.RequestID)
	}
	select {
	case text := <-backend.steered:
		if text != "Use the second approach." {
			t.Fatalf("the turn got %q", text)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the message did not reach the running turn")
	}
	running := f.status(f.receipt.RequestID)
	if running.Status != working || len(running.SentNow) != 1 || running.SentNow[0].Text != "Use the second approach." || running.SentNow[0].Sender != Coordinator {
		t.Fatalf("running request = %+v", running)
	}
	if !slices.ContainsFunc(running.ToolGroups, func(group ToolGroup) bool {
		return group.Kind == sentNowKind && group.Call == "Use the second approach."
	}) {
		t.Fatalf("steps = %+v, want the message as a step", running.ToolGroups)
	}
	if ids := f.Snapshot().Workers[0].RequestIDs; len(ids) != 2 {
		t.Fatalf("request IDs = %q, want no request for the message", ids)
	}
	if status := f.status(waiting.RequestID); status.Status != queued {
		t.Fatalf("queued message = %q, want it still queued", status.Status)
	}

	// A retry with the same submission ID returns the receipt and sends nothing.
	again, err := f.submitNow("Use the second approach.", "now-1")
	if err != nil || !reflect.DeepEqual(again, receipt) {
		t.Fatalf("retry = %+v, %v; want %+v", again, err, receipt)
	}
	select {
	case text := <-backend.steered:
		t.Fatalf("the retry sent %q again", text)
	case <-time.After(200 * time.Millisecond):
	}

	f.backend.replies <- "Done with the second approach"
	if done := f.wait(f.receipt.RequestID); done.Status != completed {
		t.Fatalf("request = %+v", done)
	}
	f.mu.Lock()
	run, _ := f.workerLocked(f.receipt.WorkerID)
	task, later := f.reviewTaskLocked(run.worker, f.requests[f.receipt.RequestID].request)
	f.mu.Unlock()
	history := f.conversationBefore(run, 3)
	if !strings.Contains(history, "Use the second approach.") {
		t.Fatalf("conversation excerpts = %q, want the message sent now", history)
	}
	if !later || !strings.Contains(task, "First task") || !strings.Contains(task, "Use the second approach.") {
		t.Fatalf("review task = %q, want the task and the message sent now", task)
	}
}

func TestSendNowRefusesWhatCannotGoIntoTheRunningTurn(t *testing.T) {
	t.Run("runtime cannot", func(t *testing.T) {
		f, _ := startNowFixture(t, "this session reads its task as plain text")
		_, err := f.submitNow("Now please.", "")
		if !errors.Is(err, ErrSendNowRefused) || !strings.Contains(err.Error(), sendNowUnsupported) {
			t.Fatalf("send now = %v, want the refusal %q", err, sendNowUnsupported)
		}
		if ids := f.Snapshot().Workers[0].RequestIDs; len(ids) != 1 {
			t.Fatalf("a refused message was recorded: %q", ids)
		}
		if reason := f.Snapshot().Workers[0].SendNowUnavailable; !strings.Contains(reason, "plain text") {
			t.Fatalf("worker says send now is available: %q", reason)
		}
	})

	t.Run("worker of another conversation", func(t *testing.T) {
		f, backend := startNowFixture(t, "")
		_, err := f.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Now please.", Delivery: DeliveryNow,
			WorkerOwner: WorkerOwner{OwnerID: "other", OwnerLabel: "Other"}}, Coordinator)
		if !errors.Is(err, ErrSendNowRefused) || !strings.Contains(err.Error(), "another conversation") {
			t.Fatalf("send now = %v", err)
		}
		if len(backend.steered) != 0 {
			t.Fatal("a refused message reached the turn")
		}
	})

	t.Run("cancel under way", func(t *testing.T) {
		f, _ := startNowFixture(t, "")
		f.submit("Interrupting message", DeliveryInterrupt)
		_, err := f.submitNow("Now please.", "")
		if !errors.Is(err, ErrSendNowRefused) || !strings.Contains(err.Error(), "being stopped") {
			t.Fatalf("send now = %v", err)
		}
	})

	t.Run("turn ended", func(t *testing.T) {
		f, _ := startNowFixture(t, "")
		f.mu.Lock()
		run, _ := f.workerLocked(f.receipt.WorkerID)
		run.active.steering = &worker.Steering{}
		f.mu.Unlock()
		_, err := f.submitNow("Now please.", "")
		if !errors.Is(err, ErrSendNowRefused) || !strings.Contains(err.Error(), "no turn") {
			t.Fatalf("send now = %v", err)
		}
		if status := f.status(f.receipt.RequestID); len(status.SentNow) != 0 {
			t.Fatalf("a refused message was recorded: %+v", status.SentNow)
		}
	})
}

func TestSendNowToAnIdleWorkerIsANormalSubmit(t *testing.T) {
	f, _ := startNowFixture(t, "")
	f.backend.replies <- "First reply"
	f.wait(f.receipt.RequestID)

	receipt, err := f.submitNow("Next task", "")
	if err != nil {
		t.Fatal(err)
	}
	if receipt.RequestID == f.receipt.RequestID || receipt.SentIntoRunningRequest {
		t.Fatalf("receipt = %+v, want a new request", receipt)
	}
	if run := f.run(); !strings.Contains(run.request.Task, "Next task") {
		t.Fatalf("the worker ran %q", run.request.Task)
	}
}
