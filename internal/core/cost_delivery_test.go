package core

import (
	"context"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// startCostDelivery starts a writer on the interrupt backend and returns the
// worker.Request of its first request, whose callback a Codex session keeps
// after the turn ended.
func startCostDelivery(t *testing.T, backend func(interruptBackend) worker.Backend) (*interruptFixture, worker.Request) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	ctx, stop := context.WithCancel(t.Context())
	service, err := NewService(ctx, t.TempDir(), "", "")
	if err != nil {
		stop()
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(); service.WaitForShutdown() })
	base := newInterruptBackend(t, "")
	service.backends.Register(worker.Codex, backend(base))
	f := &interruptFixture{T: t, Service: service, backend: base, owner: WorkerOwner{OwnerID: "owner", OwnerLabel: "Cost project"}}
	input := StartInput{Repository: initStartupTestRepository(t), Role: writing, WorkerOwner: f.owner, Task: "First task"}
	if f.receipt, err = service.Start(input); err != nil {
		t.Fatal(err)
	}
	first := f.run().request
	f.checkout = first.Checkout
	return f, first
}

func TestUsageAfterAnInterruptStaysWithTheInterruptedRequest(t *testing.T) {
	f, first := startCostDelivery(t, func(b interruptBackend) worker.Backend { return b })
	first.ObserveRequestUsage(worker.RequestUsage{Tokens: tokens(100, 10, 0), HasTokens: true})

	interrupting, err := f.Submit(SubmitInput{
		WorkerID: f.receipt.WorkerID, Task: "Change course", Delivery: DeliveryInterrupt, WorkerOwner: f.owner,
	}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	second := f.run().request
	if _, err := f.Wait(t.Context(), f.receipt.RequestID); err != nil {
		t.Fatal(err)
	}

	// The runtime reports the interrupted turn's last model call while the
	// next request already runs.
	first.ObserveRequestUsage(worker.RequestUsage{Tokens: tokens(30, 3, 0), HasTokens: true})
	second.ObserveRequestUsage(worker.RequestUsage{Tokens: tokens(7, 1, 0), HasTokens: true, Final: true})
	f.backend.replies <- "Changed course"
	if _, err := f.Wait(t.Context(), interrupting.RequestID); err != nil {
		t.Fatal(err)
	}

	stopped, err := f.Status(f.receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	next, err := f.Status(interrupting.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if stopped.Status != canceled || stopped.Cost.State != CostPartial || stopped.Cost.Tokens.InputTokens != 130 || stopped.Cost.Tokens.OutputTokens != 13 {
		t.Fatalf("interrupted request = %q, %+v, want partial with 130 in / 13 out including the late update", stopped.Status, stopped.Cost)
	}
	if next.Cost.State != CostMeasured || next.Cost.Tokens.InputTokens != 7 {
		t.Fatalf("next request = %+v, want only its own 7 in", next.Cost)
	}
}

func TestUsageAfterSendNowStaysWithTheRunningRequest(t *testing.T) {
	var steered chan string
	f, first := startCostDelivery(t, func(b interruptBackend) worker.Backend {
		steered = make(chan string, 4)
		return nowBackend{interruptBackend: b, steered: steered}
	})
	first.ObserveRequestUsage(worker.RequestUsage{Tokens: tokens(100, 10, 0), HasTokens: true})

	receipt, err := f.submitNow("Use the second approach.", "now-1")
	if err != nil || !receipt.SentIntoRunningRequest || receipt.RequestID != f.receipt.RequestID {
		t.Fatalf("receipt = %+v, %v, want the running request", receipt, err)
	}
	<-steered
	first.ObserveRequestUsage(worker.RequestUsage{Tokens: tokens(60, 6, 0), HasTokens: true, Final: true})
	f.backend.replies <- "Done"
	if _, err := f.Wait(t.Context(), f.receipt.RequestID); err != nil {
		t.Fatal(err)
	}

	followUp, err := f.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Next", WorkerOwner: f.owner}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	second := f.run().request
	second.ObserveRequestUsage(worker.RequestUsage{Tokens: tokens(5, 1, 0), HasTokens: true, Final: true})
	f.backend.replies <- "Next done"
	if _, err := f.Wait(t.Context(), followUp.RequestID); err != nil {
		t.Fatal(err)
	}

	running, err := f.Status(f.receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	next, err := f.Status(followUp.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if len(running.SentNow) != 1 || running.Cost.State != CostMeasured || running.Cost.Tokens.InputTokens != 160 {
		t.Fatalf("request that took the message = %+v, %+v, want 160 in: its turn before and after the message", running.SentNow, running.Cost)
	}
	if next.Cost.Tokens.InputTokens != 5 {
		t.Fatalf("next request = %+v, want only its own 5 in", next.Cost)
	}
}
