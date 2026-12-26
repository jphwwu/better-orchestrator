package core

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestInterruptedWriterHasNoProvenFinalRevision(t *testing.T) {
	run := workerRun{worker: Worker{Role: writing}}
	for _, state := range []string{working, queued} {
		r := &requestRun{request: Request{Status: state}}
		if state == working {
			r.request.Revision = RequestRevision{Head: "start"}
		}
		end, changed, err := run.recoverOutcome(r)
		got := end.request
		if err != nil || !changed || got.Status != interrupted || got.FinishedRevision != (RequestRevision{}) || got.Revision != r.request.Revision {
			t.Fatalf("recovered %s: %+v, %v", state, got, err)
		}
		if state == queued {
			if !strings.Contains(got.Error, "queued") || strings.Contains(got.Error, "may have") {
				t.Fatalf("queued request: %s", got.Error)
			}
			continue
		}
		assertWorktreeOutcome(t, got, "", "", `"unknown"`)
		if !strings.Contains(got.Error, "may have") || !strings.Contains(got.Error, "changes") {
			t.Fatalf("missing recovery guidance: %s", got.Error)
		}
	}
}

// 24 permutations of four acknowledgments, two orders of the two kinds
// of wait per owner, and twelve positions for a concurrent receipt replay.
// Each seed selects a schedule directly, independently of earlier seeds.
func TestDispatchDeliveryMatrix(t *testing.T) {
	for seed := range 24 * 2 * 2 * 12 {
		t.Run(fmt.Sprintf("seed_%04d", seed), func(t *testing.T) {
			runDispatchSchedule(t, seed, false)
		})
	}
}

// Exercise the same transitions with synced files and a fresh service at
// each boundary, including before dispatch and after an effect but before
// recording completion. Keep disk syncs out of the larger permutation test.
func TestDispatchDeliveryCrashBoundaries(t *testing.T) {
	for slot := range 12 {
		seed := slot * 85 // Vary the wait and ack orders while retaining seed%12 == slot.
		t.Run(fmt.Sprintf("seed_%04d", seed), func(t *testing.T) {
			runDispatchSchedule(t, seed, true)
		})
	}
}

// Race two clients both on initial admission and on replay. The order
// in which Submit takes the lock must not affect the receipt or the queue.
func concurrentDispatch(t *testing.T, s *Service, input SubmitInput) Receipt {
	t.Helper()
	var group sync.WaitGroup
	var results [2]Receipt
	var errs [2]error
	start := make(chan struct{})
	for i := range results {
		group.Go(func() {
			<-start
			results[i], errs[i] = s.Submit(input, Coordinator)
		})
	}
	close(start)
	group.Wait()
	if err := errors.Join(errs[:]...); err != nil || results[0].RequestID == "" || results[0].WorkerID != input.WorkerID ||
		!reflect.DeepEqual(results[0], results[1]) {
		t.Fatalf("concurrent receipts: %+v, %v", results, err)
	}
	return results[0]
}

func runDispatchSchedule(t *testing.T, seed int, durable bool) {
	var trace []string
	step := func(action string) { trace = append(trace, action) }
	defer func() {
		t.Logf("seed %04d: %s", seed, strings.Join(trace, " -> "))
	}()
	dir := ""
	if durable {
		dir = t.TempDir()
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s := newService(ctx, dir, "", "")
	s.historyCheck = !durable // Use the existing no-write mode only for the in-memory schedules.
	const workerID = "worker_dispatch"
	// The test consumes the actual dispatch queue in place of the runtime
	// goroutine. No checkout or external program is needed.
	run := &workerRun{worker: Worker{ID: workerID, Role: writing, Worktree: &Worktree{}, Status: ready}, stopped: make(chan struct{})}
	s.workers = []*workerRun{run}

	input := SubmitInput{WorkerID: workerID, WorkerOwner: WorkerOwner{OwnerID: bundleOwner}, SubmissionID: "original", Task: "append A"}
	var effects []string
	step("submit A twice concurrently")
	first := concurrentDispatch(t, s, input)
	defer s.requests[first.RequestID].cancel()
	position := 0
	// A repeated submission by the first owner must not take ownership back.
	boundary := func() {
		slot := position
		position++
		if slot != seed%12 {
			return
		}
		if durable {
			step("recover")
			s = newService(ctx, dir, "", "")
			if err := s.restore(); err != nil {
				t.Fatal(err)
			}
			s.restoreBundles()
			if len(s.workers) != 1 || len(s.historyProblems) != 0 {
				t.Fatalf("recovery: %+v", s.historyProblems)
			}
			run = s.workers[0]
			run.stopped = make(chan struct{})
		}
		step("replay A twice concurrently")
		if got := concurrentDispatch(t, s, input); !reflect.DeepEqual(got, first) {
			t.Fatalf("replay: %+v, want %+v", got, first)
		}
		step("reject conflicting payload")
		conflict := input
		conflict.Task = "append X"
		if _, err := s.Submit(conflict, Coordinator); err == nil || !strings.Contains(err.Error(), "different submission") {
			t.Fatalf("changed task with same ID: %v", err)
		}
	}
	execute := func(receipt Receipt, task string) {
		step("execute " + task)
		active, _ := s.nextRequest(run)
		if active == nil || active.request.RequestID != receipt.RequestID || active.request.Task != task {
			t.Fatalf("wrong dispatch for %s", task)
		}
		effects = append(effects, active.request.Task)
		if task == input.Task {
			boundary()
			if durable && seed%12 == 1 {
				return
			}
		}
		s.mu.Lock()
		end := run.ending(active, completed, nil)
		end.request.Reply = task
		err := s.finishRequestLocked(run, active, end, nil)
		s.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
	}
	boundary()
	if !durable || seed%12 != 0 {
		execute(first, input.Task)
	} else {
		position++ // The restart preceded the first execution.
	}
	wantStatus := completed
	if durable && seed%12 < 2 {
		wantStatus = interrupted
	}
	var ids [4]string
	names := [4]string{"A single", "A bundle", "B single", "B bundle"}
	var second Receipt
	// An unanswered wait is repeated before confirmation. The new
	// owner's bundle also contains its own result, the single wait does not.
	read := func(index int, repeat bool) {
		t.Helper()
		owner := bundleOwner
		if index >= 2 {
			owner = otherOwner
		}
		step(fmt.Sprintf("%s repeat=%t", names[index], repeat))
		var id string
		var got RequestStatus
		if index%2 == 0 {
			status, err := s.WaitRequests(ctx, []string{first.RequestID}, owner, false, WaitOptions{})
			if err != nil {
				t.Fatal(err)
			}
			got, id = status, status.AckID
		} else {
			b, err := s.WaitAnyBundle(ctx, owner, "", 0)
			want := []string{first.RequestID}
			if index == 3 {
				want = append(want, second.RequestID)
			}
			if err != nil || b.Repeat != repeat || !slices.Equal(requestIDs(b), want) {
				t.Fatalf("bundle %v, repeat=%t, %v, want %v", requestIDs(b), b.Repeat, err, want)
			}
			if index == 3 && (b.Statuses[1].WorkerID != workerID || b.Statuses[1].Reply != "append B") {
				t.Fatal("wrong second result")
			}
			got, id = b.Statuses[0], b.ID
		}
		if got.WorkerID != workerID || got.RequestID != first.RequestID || got.Status != wantStatus || got.Task != input.Task ||
			(wantStatus == completed && got.Reply != input.Task) ||
			id == "" || (repeat && id != ids[index]) || (!repeat && slices.Contains(ids[:], id)) {
			t.Fatalf("unexpected result or ack: %+v, id %q, prior IDs %v", got, id, ids)
		}
		ids[index] = id
	}
	for owner := range 2 {
		if owner == 1 {
			boundary()
			step("transfer by submitting B twice concurrently")
			second = concurrentDispatch(t, s, SubmitInput{WorkerID: workerID, WorkerOwner: WorkerOwner{OwnerID: otherOwner}, SubmissionID: "transfer", Task: "append B"})
			defer s.requests[second.RequestID].cancel()
			execute(second, "append B")
			step("former owner reads A")
			old, err := s.WaitRequests(ctx, []string{first.RequestID}, bundleOwner, false, WaitOptions{})
			if err != nil || old.AckID != "" || old.RequestID != first.RequestID {
				t.Fatalf("former owner: %+v, %v", old, err)
			}
		}
		order := (seed / 12 >> owner) & 1
		for i := range 2 {
			index := 2*owner + (i ^ order)
			read(index, false)
			boundary()
			read(index, true)
		}
	}
	step("reject foreign IDs")
	for i, id := range ids {
		foreign := otherOwner
		if i >= 2 {
			foreign = bundleOwner
		}
		if err := s.AckDelivery(foreign, false, id); !errors.Is(err, ErrUnknownAck) {
			t.Fatalf("foreign ack %d: %v", i, err)
		}
	}
	boundary()
	deliveredA, deliveredB := false, false
	check := func() {
		t.Helper()
		if run.worker.OwnerID != otherOwner || s.requests[first.RequestID].request.delivered != deliveredA ||
			s.requests[second.RequestID].request.delivered != deliveredB {
			t.Fatalf("expected B to own both, delivered A=%t B=%t", deliveredA, deliveredB)
		}
	}
	check()
	remaining := []int{0, 1, 2, 3}
	for rank := seed / 48; len(remaining) > 0; {
		pick := rank % len(remaining)
		rank /= len(remaining)
		index := remaining[pick]
		remaining = slices.Delete(remaining, pick, pick+1)
		owner := bundleOwner
		if index >= 2 {
			owner = otherOwner
			deliveredA = true
			deliveredB = deliveredB || index == 3
		}
		step("ack " + names[index] + ", lose response")
		if err := s.AckDelivery(owner, false, ids[index]); err != nil {
			t.Fatal(err)
		}
		boundary()
		check()
		step("retry ack " + names[index])
		if err := s.AckDelivery(owner, false, ids[index]); err != nil {
			t.Fatal(err)
		}
		check()
		if index == 2 && !deliveredB {
			read(3, true) // A single ack leaves the issued bundle intact.
		}
	}
	wantEffects := []string{"append A", "append B"}
	if durable && seed%12 == 0 {
		wantEffects = wantEffects[1:]
	}
	if position != 12 || !slices.Equal(effects, wantEffects) || run.active != nil || len(run.queue) != 0 ||
		!slices.Equal(run.worker.RequestIDs, []string{first.RequestID, second.RequestID}) || len(s.bundles) != 0 {
		t.Fatalf("effects %v, requests %v, pending bundles %d, boundaries %d", effects, run.worker.RequestIDs, len(s.bundles), position)
	}
}
