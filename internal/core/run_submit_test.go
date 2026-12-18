package core

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRunSubmitQueuesAndAddressesOnlyItsConversationWorkers(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	var workers []string
	for i := range 9 {
		id := fmt.Sprintf("worker_%d", i)
		addRunSubmitWorker(f, id, bundleOwner, runLabel)
		workers = append(workers, id)
	}
	busy := workers[0]
	f.work(busy, "request_running")
	addRunSubmitWorker(f, "foreign", otherOwner, runLabel)
	addRunSubmitWorker(f, "unowned", "", runLabel)
	addRunSubmitWorker(f, "other_run", bundleOwner, "run-b")
	addRunSubmitWorker(f, "reviewer", bundleOwner, runLabel).worker.ReviewOf = "request_running"
	verifier := addRunSubmitWorker(f, "verifier", bundleOwner, runLabel)
	verifier.worker.ReviewOf = "request_running"
	verifier.worker.Kind = "verifier"

	result, err := f.SubmitRun(t.Context(), runFollowUpInput(), false)
	if err != nil || len(result.Entries) != len(workers) || result.Error != "" {
		t.Fatalf("run submit = %+v, %v, want nine receipts", result, err)
	}
	for _, entry := range result.Entries {
		if !slices.Contains(workers, entry.WorkerID) || entry.Receipt == nil || entry.Receipt.WorkerID != entry.WorkerID {
			t.Fatalf("unexpected entry: %+v", entry)
		}
		status, err := f.Status(entry.Receipt.RequestID)
		if err != nil || status.Task != runFollowUpInput().Task {
			t.Fatalf("submitted request = %+v, %v", status, err)
		}
		if entry.WorkerID == busy && status.Status != queued {
			t.Fatalf("busy worker request is %s, want queued", status.Status)
		}
		workers = slices.DeleteFunc(workers, func(id string) bool { return id == entry.WorkerID })
	}
	for _, w := range f.List().Workers {
		if slices.Contains([]string{"foreign", "unowned", "other_run", "reviewer", "verifier"}, w.ID) && len(w.RequestIDs) != 0 {
			t.Fatalf("worker %s got a follow-up: %v", w.ID, w.RequestIDs)
		}
	}
}

func TestRunSubmitNormalizesTheLabelForTargetsAndSubmissionIDs(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	run := addRunSubmitWorker(f, "worker_1", bundleOwner, "Release audit")
	input := runFollowUpInput()
	input.SubmissionID = "retry-normalized-label"
	input.RunLabel = " \x1b[31mRelease\x1b[0m\taudit\n"
	first, err := f.SubmitRun(t.Context(), input, false)
	if err != nil || first.RunLabel != "Release audit" || len(first.Entries) != 1 || first.Entries[0].Receipt == nil {
		t.Fatalf("submit with an unnormalized label = %+v, %v", first, err)
	}
	input.RunLabel = "Release audit"
	retry, err := f.SubmitRun(t.Context(), input, false)
	if err != nil || !reflect.DeepEqual(retry, first) || len(run.worker.RequestIDs) != 1 {
		t.Fatalf("submit with the normalized label = %+v, %v, want original result %+v", retry, err, first)
	}
}

func TestRunSubmitReportsClosedWorkersAndContinuesPastARefusal(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	addRunSubmitWorker(f, "refusing", bundleOwner, runLabel).worker.WorktreeRemoved = true
	addRunSubmitWorker(f, "closed", bundleOwner, runLabel).worker.Closed = true
	addRunSubmitWorker(f, "accepting", bundleOwner, runLabel)

	result, err := f.SubmitRun(t.Context(), runFollowUpInput(), false)
	if err != nil || len(result.Entries) != 2 || result.ClosedWorkers != 1 || result.Error != "" {
		t.Fatalf("run submit = %+v, %v, want two open worker entries and one closed worker counted", result, err)
	}
	entries := make(map[string]RunSubmitEntry)
	for _, entry := range result.Entries {
		entries[entry.WorkerID] = entry
	}
	if entry := entries["refusing"]; !strings.Contains(entry.Error, "worktree was removed") || entry.Receipt != nil {
		t.Fatalf("open worker entry = %+v, want a worktree refusal", entry)
	}
	if entry := entries["accepting"]; entry.Receipt == nil || entry.Error != "" {
		t.Fatalf("accepting worker did not get a receipt: %+v", entry)
	}
}

func TestRunSubmitRefusesARunWithNoOpenWorkerAndCountsClosedWorkers(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	addRunSubmitWorker(f, "closed1", bundleOwner, runLabel).worker.Closed = true
	addRunSubmitWorker(f, "closed2", bundleOwner, runLabel).worker.Closed = true
	addRunSubmitWorker(f, "foreign", otherOwner, runLabel)

	input := runFollowUpInput()
	for _, test := range []struct {
		label  string
		closed int
	}{
		{runLabel, 2},
		{"missing", 0},
	} {
		input.RunLabel = test.label
		result, err := f.SubmitRun(t.Context(), input, false)
		if err != nil || result.ClosedWorkers != test.closed || len(result.Entries) != 0 ||
			!strings.Contains(result.Error, fmt.Sprintf("%d closed", test.closed)) || !strings.Contains(result.Error, "no open worker") {
			t.Fatalf("run submit %q = %+v, %v, want no open worker and %d closed", test.label, result, err, test.closed)
		}
	}
}

func TestRunSubmitReplaysAReceiptEvenAfterTheLastWorkerCloses(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	worker := addRunSubmitWorker(f, "accepted", bundleOwner, runLabel)
	addRunSubmitWorker(f, "already_closed", bundleOwner, runLabel).worker.Closed = true
	input := runFollowUpInput()
	input.SubmissionID = "retry-after-close"

	first, err := f.SubmitRun(t.Context(), input, false)
	if err != nil || first.Error != "" || first.ClosedWorkers != 1 || len(first.Entries) != 1 ||
		first.Entries[0].Receipt == nil || first.Entries[0].WorkerID != "accepted" {
		t.Errorf("mixed run = %+v, %v, want one receipt and one closed worker counted", first, err)
	}
	worker.worker.Closed = true

	retry, err := f.SubmitRun(t.Context(), input, false)
	if err != nil || retry.Error != "" || retry.ClosedWorkers != 2 || !reflect.DeepEqual(retry.Entries, first.Entries) {
		t.Fatalf("retry = %+v, %v, want the earlier receipt and two closed workers counted", retry, err)
	}
	if len(worker.worker.RequestIDs) != 1 {
		t.Fatalf("retry recorded another request: %v", worker.worker.RequestIDs)
	}
}

func TestRunSubmitCountsAWorkerThatClosesBeforeAdmission(t *testing.T) {
	t.Parallel()
	t.Run("worker is still addressable", func(t *testing.T) {
		checkRunSubmitCountsConcurrentClosure(t, false)
	})
	t.Run("startup ended", func(t *testing.T) {
		checkRunSubmitCountsConcurrentClosure(t, true)
	})
}

func checkRunSubmitCountsConcurrentClosure(t *testing.T, startupEnded bool) {
	t.Helper()
	f := newRunFixture(t)
	first := addRunSubmitWorker(f, "first", bundleOwner, runLabel)
	closing := addRunSubmitWorker(f, "closing", bundleOwner, runLabel)
	closing.worker.StartupPending = true
	closing.startupDone = make(chan struct{})
	type outcome struct {
		result RunSubmitResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := f.SubmitRun(t.Context(), runFollowUpInput(), false)
		done <- outcome{result, err}
	}()
	deadline := time.After(5 * time.Second)
	for {
		f.mu.Lock()
		if len(first.worker.RequestIDs) == 1 {
			closing.worker.Closed = true
			closing.worker.StartupPending = false
			if startupEnded {
				closing.worker.StartupFailed = true
				f.failedStarts[closing.worker.ID] = closing.worker
				f.removeWorkerLocked(closing)
			}
			close(closing.startupDone)
			f.mu.Unlock()
			break
		}
		f.mu.Unlock()
		select {
		case <-deadline:
			t.Fatal("the first worker did not accept the follow-up")
		case <-time.After(time.Millisecond):
		}
	}
	select {
	case got := <-done:
		result := got.result
		if got.err != nil || result.Error != "" || result.ClosedWorkers != 1 || len(result.Entries) != 1 ||
			result.Entries[0].WorkerID != "first" || result.Entries[0].Receipt == nil {
			t.Fatalf("run submit = %+v, %v, want one receipt and the worker that just closed counted", result, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run submit did not finish")
	}
	next, err := f.SubmitRun(t.Context(), runFollowUpInput(), false)
	if err != nil || next.Error != "" || next.ClosedWorkers != 1 || len(next.Entries) != 1 || next.Entries[0].Receipt == nil {
		t.Fatalf("later run submit = %+v, %v, want the closed worker still counted", next, err)
	}
}

func TestRunSubmitRechecksOwnershipAfterWaitingToSendIntoATurn(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	addRunSubmitWorker(f, "worker_one", bundleOwner, runLabel)
	running := f.work("worker_one", "request_running")
	running.steering = newSteering()
	gate := newGatedDelivery()
	defer running.steering.Attach(gate.deliver)()

	first := make(chan error, 1)
	go func() {
		_, err := f.Submit(SubmitInput{WorkerID: "worker_one", Task: "Earlier message", Delivery: DeliveryNow,
			WorkerOwner: WorkerOwner{OwnerID: bundleOwner}}, Coordinator)
		first <- err
	}()
	gate.awaitStart(t)

	input := runFollowUpInput()
	input.Delivery = DeliveryNow
	input.SubmissionID = "waiting-to-send"
	type outcome struct {
		result RunSubmitResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := f.SubmitRun(t.Context(), input, false)
		done <- outcome{result, err}
	}()
	deadline := time.After(5 * time.Second)
	for {
		f.mu.Lock()
		waiting := len(f.sendingNow) == 1
		f.mu.Unlock()
		if waiting {
			break
		}
		select {
		case <-deadline:
			t.Fatal("run submit did not wait for the earlier message")
		case <-time.After(time.Millisecond):
		}
	}

	if _, err := f.Submit(SubmitInput{WorkerID: "worker_one", Task: "Transfer ownership",
		WorkerOwner: WorkerOwner{OwnerID: otherOwner}}, Coordinator); err != nil {
		t.Fatal(err)
	}
	gate.release <- nil
	gate.release <- nil
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if got.err != nil || len(got.result.Entries) != 1 || got.result.Entries[0].Receipt != nil ||
			!strings.Contains(got.result.Entries[0].Error, "no longer belongs") {
			t.Fatalf("run submit after ownership transfer = %+v, %v, want a refusal", got.result, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run submit did not finish")
	}
}

func TestRunSubmitRetriesAfterACanceledPartialSubmissionAndServiceRestart(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	first := addRunSubmitWorker(f, "first", bundleOwner, runLabel)
	blocked := addRunSubmitWorker(f, "next", bundleOwner, runLabel)
	for _, run := range []*workerRun{first, blocked} {
		id := "request_start_" + run.worker.ID
		f.finishNow(run.worker.ID, id)
		if err := f.writeRecord(run.worker, f.requests[id].request); err != nil {
			t.Fatal(err)
		}
	}
	blocked.worker.StartupPending = true
	blocked.startupDone = make(chan struct{})
	input := runFollowUpInput()
	input.SubmissionID = "retry-run"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stopped := make(chan error, 1)
	go func() {
		_, err := f.SubmitRun(ctx, input, false)
		stopped <- err
	}()

	var accepted string
	deadline := time.After(5 * time.Second)
	for accepted == "" {
		for _, w := range f.List().Workers {
			if w.ID == "first" && len(w.RequestIDs) == 2 {
				accepted = w.LatestRequestID
			}
		}
		select {
		case <-deadline:
			t.Fatal("the first worker did not accept the follow-up")
		case <-time.After(time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-stopped:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("interrupted run submit returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the interrupted submit kept waiting for the second worker")
	}

	f.restartRun()
	for _, worker := range f.workers {
		worker.stopped = make(chan struct{})
	}
	result, err := f.SubmitRun(t.Context(), input, false)
	if err != nil || len(result.Entries) != 2 || result.Error != "" {
		t.Fatalf("retry = %+v, %v, want two receipts", result, err)
	}
	for _, entry := range result.Entries {
		if entry.Receipt == nil || (entry.WorkerID == "first" && entry.Receipt.RequestID != accepted) {
			t.Fatalf("retry entry for %s = %+v, first accepted request was %s", entry.WorkerID, entry, accepted)
		}
	}
	again, err := f.SubmitRun(t.Context(), input, false)
	if err != nil || !reflect.DeepEqual(again, result) {
		t.Fatalf("replayed run = %+v, %v, want %+v", again, err, result)
	}
	for _, worker := range f.List().Workers {
		if len(worker.RequestIDs) != 2 {
			t.Fatalf("worker %s has requests %v, want its initial task and one follow-up", worker.ID, worker.RequestIDs)
		}
	}
}

func addRunSubmitWorker(f *runFixture, id, owner, label string) *workerRun {
	f.t.Helper()
	run := f.addWorker(id, owner, label)
	// Drive the workers' states through the fixture instead of launching a runtime.
	run.stopped = make(chan struct{})
	return run
}

func runFollowUpInput() SubmitInput {
	return SubmitInput{RunLabel: runLabel, Task: "Follow up with each worker.", WorkerOwner: WorkerOwner{OwnerID: bundleOwner}}
}
