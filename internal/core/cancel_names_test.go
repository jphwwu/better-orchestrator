package core

import (
	"reflect"
	"testing"
)

func TestCancelNamesTheStoppedCorrectionRequestAndChain(t *testing.T) {
	t.Parallel()
	f := startCorrectionFixture(t, 2)
	_, fixID := f.fix()

	stopped, err := f.Cancel(f.original.WorkerID, CancelOptions{})
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(stopped.RequestIDs, []string{fixID}) {
		t.Fatalf("canceled_request_ids = %v, want [%s]", stopped.RequestIDs, fixID)
	}
	want := []CanceledRequest{{RequestID: fixID, Kind: kindCorrection, BelongsTo: f.original.RequestID, StartedBy: "service"}}
	if !reflect.DeepEqual(stopped.Requests, want) {
		t.Fatalf("canceled_requests = %+v, want %+v", stopped.Requests, want)
	}
	if stopped.StoppedCorrection == nil || stopped.StoppedCorrection.RootRequestID != f.original.RequestID ||
		stopped.StoppedCorrection.Round != 1 || stopped.StoppedCorrection.RootStatus != completed {
		t.Fatalf("stopped_correction = %+v", stopped.StoppedCorrection)
	}
	if root := f.wait(f.original.RequestID); root.Status != completed {
		t.Fatalf("the task request of the chain is %s, want completed", root.Status)
	}
}

func TestCancelNamesAReviewerWithItsWriterRequest(t *testing.T) {
	t.Parallel()
	f := startCorrectionFixture(t, 1)
	review := f.original.Review

	stopped, err := f.Cancel(review.ReviewerWorkerID, CancelOptions{})
	if err != nil {
		t.Fatal(err)
	}

	want := []CanceledRequest{{RequestID: review.ReviewerRequestID, Kind: kindReview, BelongsTo: f.original.RequestID, StartedBy: "service"}}
	if !reflect.DeepEqual(stopped.Requests, want) {
		t.Fatalf("canceled_requests = %+v, want %+v", stopped.Requests, want)
	}
	if stopped.StoppedCorrection == nil || stopped.StoppedCorrection.RootRequestID != f.original.RequestID {
		t.Fatalf("stopped_correction = %+v", stopped.StoppedCorrection)
	}
}

func TestCancelNamesActiveTaskAndQueuedFollowUp(t *testing.T) {
	t.Parallel()
	f := startCorrectionFixture(t, 0)
	f.reviewer.reply <- actionableVerdict
	f.wait(f.original.Review.ReviewerRequestID)
	active, err := f.Submit(SubmitInput{WorkerID: f.original.WorkerID, Task: "First", WorkerOwner: WorkerOwner{OwnerID: "owner"}}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	f.turn(f.writer)
	queued, err := f.Submit(SubmitInput{WorkerID: f.original.WorkerID, Task: "Second", WorkerOwner: WorkerOwner{OwnerID: "owner"}}, User)
	if err != nil {
		t.Fatal(err)
	}

	stopped, err := f.Cancel(f.original.WorkerID, CancelOptions{})
	if err != nil {
		t.Fatal(err)
	}

	want := []CanceledRequest{
		{RequestID: active.RequestID, Kind: kindFollowUp, StartedBy: string(Coordinator)},
		{RequestID: queued.RequestID, Kind: kindFollowUp, StartedBy: string(User)},
	}
	if !reflect.DeepEqual(stopped.Requests, want) || !reflect.DeepEqual(stopped.RequestIDs, []string{active.RequestID, queued.RequestID}) {
		t.Fatalf("answer = %+v, want requests %+v", stopped, want)
	}
	if stopped.StoppedCorrection != nil {
		t.Fatalf("no correction chain was running: %+v", stopped.StoppedCorrection)
	}
}
