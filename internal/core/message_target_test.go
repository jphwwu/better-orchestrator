package core

import (
	"errors"
	"strings"
	"testing"
)

func TestTUIMessageRequiresTheDisplayedRequestAtAdmission(t *testing.T) {
	f, backend := startNowFixture(t, "")
	first := f.receipt.RequestID
	next := f.submit("Queued by owner", "")
	target := f.Snapshot().Workers[0].MessageTarget(first)
	if target.Latest != next.RequestID {
		t.Fatal("fixture needs a queued request newer than the running one")
	}
	f.backend.replies <- "Done"
	f.run()
	for _, mode := range []DeliveryMode{"", DeliveryNow, DeliveryInterrupt} {
		_, err := f.Submit(SubmitInput{WorkerID: target.WorkerID, Task: "For the first request", Delivery: mode, MessageTarget: &target}, User)
		if err == nil || !strings.Contains(err.Error(), "target changed") {
			t.Fatalf("delivery %q did not refuse a successor: %v", mode, err)
		}
	}
	if len(backend.steered) != 0 || len(f.Snapshot().Workers[0].RequestIDs) != 2 || f.status(next.RequestID).Status != working {
		t.Fatal("a stale message reached, interrupted or queued behind the successor")
	}
	f.backend.replies <- "Finished"
	f.wait(next.RequestID)
	idle := f.Snapshot().Workers[0].MessageTarget("")
	for _, mode := range []DeliveryMode{DeliveryNow, DeliveryInterrupt} {
		if _, err := f.Submit(SubmitInput{WorkerID: idle.WorkerID, Task: "No fallback", Delivery: mode, MessageTarget: &idle}, User); err == nil {
			t.Fatalf("idle delivery %q silently became a new request", mode)
		}
	}
}

func TestTUIMessageKeepsUserEvidenceAndOwner(t *testing.T) {
	f, backend := startNowFixture(t, "")
	target := f.Snapshot().Workers[0].MessageTarget(f.receipt.RequestID)
	input := SubmitInput{WorkerID: target.WorkerID, Task: "Check the empty ID", Delivery: DeliveryNow, SubmissionID: "tui-1", MessageTarget: &target}
	for range 2 {
		receipt, err := f.Submit(input, User)
		if err != nil || !receipt.SentIntoRunningRequest || receipt.RequestID != target.Active {
			t.Fatalf("receipt %+v, %v", receipt, err)
		}
	}
	status := f.status(target.Active).CoordinatorResult(true)
	if len(backend.steered) != 1 || len(status.SentNow) != 1 || status.SentNow[0].Sender != User || status.SentNow[0].Text != input.Task {
		t.Fatalf("coordinator evidence = %+v, sends = %d", status.SentNow, len(backend.steered))
	}
	queued, err := f.Submit(SubmitInput{WorkerID: target.WorkerID, Task: "Check it again", MessageTarget: &target}, User)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.status(queued.RequestID).CoordinatorResult(false); got.Sender != User || got.Status != "queued" || f.Snapshot().Workers[0].OwnerID != f.owner.OwnerID {
		t.Fatalf("queued message changed ownership or sender: %+v", got)
	}
}

func TestTUIMessageHandlesUnavailableSteeringAndLostContext(t *testing.T) {
	f, backend := startNowFixture(t, "no steering")
	target := f.Snapshot().Workers[0].MessageTarget(f.receipt.RequestID)
	if _, err := f.Submit(SubmitInput{WorkerID: target.WorkerID, Task: "Check again", Delivery: DeliveryNow, MessageTarget: &target}, User); !errors.Is(err, ErrSendNowRefused) || len(backend.steered) != 0 || len(f.Snapshot().Workers[0].RequestIDs) != 1 {
		t.Fatalf("unsupported send now had an effect or no refusal: %v", err)
	}

	inner := newInterruptBackend(t, "")
	ending := startReadOnlyInterruptFixture(t, processEndingBackend{inner}, inner)
	target = ending.Snapshot().Workers[0].MessageTarget(ending.receipt.RequestID)
	replacement, err := ending.Submit(SubmitInput{WorkerID: target.WorkerID, Task: "Change direction", Delivery: DeliveryInterrupt, MessageTarget: &target}, User)
	if err != nil || replacement.InterruptedRequestID != target.Active {
		t.Fatalf("interrupt = %+v, %v", replacement, err)
	}
	ending.wait(target.Active)
	ending.run()
	got := ending.status(replacement.RequestID).CoordinatorResult(true)
	if got.Sender != User || got.ContextLoss == nil || got.ContextLoss.ResendRequestID != target.Active {
		t.Fatalf("lost interrupt evidence: %+v", got)
	}
}
