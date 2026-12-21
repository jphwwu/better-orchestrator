package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestTargetedResultAckSurvivesLossDelayAndConcurrentReaders(t *testing.T) {
	t.Parallel()
	f := newBundleFixture(t, "request_1")
	ids := []string{"request_1"}
	var results [2]RequestStatus
	var group sync.WaitGroup
	for i := range results {
		group.Go(func() {
			status, err := f.WaitRequests(t.Context(), ids, bundleOwner, false, WaitOptions{})
			if err != nil {
				t.Error(err)
			}
			results[i] = status
		})
	}
	group.Wait()
	id := results[0].AckID
	if id == "" || results[1].AckID != id || f.delivered(ids[0]) {
		t.Fatalf("concurrent IDs %q and %q, delivered %t", id, results[1].AckID, f.delivered(ids[0]))
	}
	f.clock = f.clock.Add(30 * 24 * time.Hour)
	f.restart()
	again, err := f.WaitRequests(t.Context(), ids, bundleOwner, false, WaitOptions{})
	if err != nil || again.AckID != id {
		t.Fatalf("recovered ack %q, %v", again.AckID, err)
	}
	first := f.wait(bundleOwner, "")
	requireBundle(t, first, false, ids...)
	read, err := f.WaitRequests(t.Context(), ids, bundleOwner, false, WaitOptions{Ack: id})
	if err != nil || !f.delivered(ids[0]) || read.AckID != "" || read.Reply != again.Reply {
		t.Fatalf("after ack: %+v, %v", read, err)
	}
	f.restart()
	replay := f.wait(bundleOwner, id)
	requireBundle(t, replay, true, ids...)
	if first.ID != replay.ID || bundleContent(t, first) != bundleContent(t, replay) {
		t.Fatal("result ack changed the outstanding bundle")
	}
	f.requireBlocks(bundleOwner, first.ID)
	f.clock = f.clock.Add(8 * 24 * time.Hour)
	if _, err := f.WaitRequests(t.Context(), ids, bundleOwner, false, WaitOptions{Ack: id}); !errors.Is(err, ErrUnknownAck) {
		t.Fatalf("expired ack = %v", err)
	}
}

func TestTargetedResultAckRequiresCurrentOwnerAtIssueAndConfirmation(t *testing.T) {
	t.Parallel()
	for _, next := range []string{"", otherOwner} {
		t.Run("new-owner-"+next, func(t *testing.T) {
			f := newBundleFixture(t, "request_1")
			read := func(owner, ack string) string {
				status, err := f.WaitRequests(t.Context(), []string{"request_1"}, owner, false, WaitOptions{Ack: ack})
				if err != nil || status.Reply == "" {
					t.Fatalf("read: %+v, %v", status, err)
				}
				return status.AckID
			}
			first := read(bundleOwner, "")
			if first == "" {
				t.Fatal("no ack for the owner")
			}
			f.workers[0].worker.OwnerID = next
			if read(bundleOwner, first) != "" || read("", "") != "" || f.delivered("request_1") {
				t.Fatal("former or unidentified owner took result")
			}
			if next == "" && read(otherOwner, "") != "" {
				t.Fatal("ack issued without an owner")
			}
			f.workers[0].worker.OwnerID = otherOwner
			requireBundle(t, f.wait(otherOwner, ""), false, "request_1")
		})
	}
}

func TestTargetedResultAckRequiresDurableStorage(t *testing.T) {
	t.Parallel()
	f := newBundleFixture(t, "request_1")
	path := f.bundleDirectoryPath()
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	wait := func(ack string) (RequestStatus, error) {
		return f.WaitRequests(t.Context(), []string{"request_1"}, bundleOwner, false, WaitOptions{Ack: ack})
	}
	if got, err := wait(""); err == nil || got.AckID != "" || f.delivered("request_1") {
		t.Fatalf("failed issue: %+v, %v", got, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	first, err := wait("")
	if err != nil || first.AckID == "" {
		t.Fatalf("retry: %+v, %v", first, err)
	}
	for _, file := range []string{filepath.Join(f.state, "request_1.json"), filepath.Join(path, confirmedAcksFile)} {
		if err := os.Rename(file, file+".saved"); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if err := os.Mkdir(file, 0700); err != nil {
			t.Fatal(err)
		}
		if _, err := wait(first.AckID); err == nil {
			t.Fatalf("confirmation succeeded with blocked %s", file)
		}
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(file+".saved", file); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		f.restart()
	}
	if got, err := wait(first.AckID); err != nil || got.AckID != "" || !f.delivered("request_1") {
		t.Fatalf("retried confirmation: %+v, %v", got, err)
	}
}

func confirmTestResult(t *testing.T, s *Service, id, owner string, private bool) {
	t.Helper()
	got, err := s.WaitRequests(t.Context(), []string{id}, owner, private, WaitOptions{})
	if err != nil || got.AckID == "" {
		t.Fatalf("targeted ack for %s: %q, %v", id, got.AckID, err)
	}
	if err := s.AckDelivery(owner, private, got.AckID); err != nil {
		t.Fatal(err)
	}
}

func TestTargetedResultAckOverlapsOtherStallsWithoutConsumingForeignResults(t *testing.T) {
	t.Parallel()
	for _, owner := range []string{bundleOwner, otherOwner, ""} {
		t.Run("result-owner-"+owner, func(t *testing.T) {
			f := newRunFixture(t)
			f.addWorker("done", owner, runLabel)
			f.finishNow("done", "request_done")
			for _, worker := range []string{"a", "b"} {
				f.addWorker(worker, bundleOwner, runLabel)
				f.stall(f.work(worker, "request_"+worker))
			}
			read := func(others ...string) RequestStatus {
				status, err := f.WaitRequests(t.Context(), append([]string{"request_done"}, others...), bundleOwner, false, WaitOptions{Stalls: true})
				if err != nil {
					t.Fatal(err)
				}
				return status
			}
			one := read("request_a", "request_a")
			both := read("request_a", "request_b", "request_a")
			if len(one.AlsoStalled) != 1 || len(both.AlsoStalled) != 2 || one.AckID == both.AckID || read("request_b", "request_a").AckID != both.AckID {
				t.Fatal("ack IDs do not identify distinct event sets")
			}
			if err := f.AckDelivery(bundleOwner, false, one.AckID); err != nil {
				t.Fatal(err)
			}
			remaining := read("request_a", "request_b")
			if len(remaining.AlsoStalled) != 1 || remaining.AlsoStalled[0].RequestID != "request_b" || f.delivered("request_done") != (owner == bundleOwner) {
				t.Fatalf("after first ack: %+v", remaining)
			}
			if err := f.AckDelivery(bundleOwner, false, both.AckID); err != nil {
				t.Fatal(err)
			}
			if got := read("request_a", "request_b"); got.AckID != "" || len(got.AlsoStalled) != 0 || f.delivered("request_done") != (owner == bundleOwner) {
				t.Fatalf("after overlapping ack: %+v", got)
			}
		})
	}
}

func TestTargetedAndBundleWaitsWithholdCanceledRequestDuringHandover(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	old := f.addWorker("worker", bundleOwner, runLabel)
	req := f.work("worker", "request_old")
	req.restart = &requestRestart{pending: true}
	old.restarting = req
	f.end("worker", canceled)
	if status, err := f.Status("request_old"); err != nil || status.RestartedAs != nil || status.Status != canceled || status.AckID != "" {
		t.Fatalf("status during handover: %+v, %v", status, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	ids := []string{"request_old"}
	if got, err := f.WaitRequests(ctx, ids, bundleOwner, false, WaitOptions{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("targeted wait during handover: %+v, %v", got, err)
	}
	f.requireBlocks(bundleOwner, "")
	// A failed handover releases the result without a link.
	f.endRestart(old, req)
	got, err := f.WaitRequests(t.Context(), ids, bundleOwner, false, WaitOptions{})
	if err != nil || got.Status != canceled || got.RestartedAs != nil || got.AckID == "" {
		t.Fatalf("after handover: %+v, %v", got, err)
	}
	requireBundle(t, f.wait(bundleOwner, ""), false, ids...)
}

func TestPrivateRestartLeavesCanceledResultForSessionConfirmation(t *testing.T) {
	t.Parallel()
	f := startRestartFixture(t, readOnly)
	result, err := f.service.RestartSessionRequest(t.Context(), RestartInput{RequestID: f.receipt.RequestID, Model: "provider/new"})
	if err != nil || result.RequestID == "" {
		t.Fatalf("restart: %+v, %v", result, err)
	}
	old, err := f.service.WaitRequests(t.Context(), []string{f.receipt.RequestID}, "session", true, WaitOptions{})
	if err != nil || old.AckID == "" || old.RestartedAs == nil || old.RestartedAs.RequestID != result.RequestID {
		t.Fatalf("canceled request: %+v, %v", old, err)
	}
	if err := f.service.AckDelivery("other", true, old.AckID); !errors.Is(err, ErrUnknownAck) {
		t.Fatalf("different session: %v", err)
	}
	if err := f.service.AckDelivery("session", true, old.AckID); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyResultsStayReadableWithoutNewAck(t *testing.T) {
	t.Parallel()
	f := newBundleFixture(t, "request_1")
	path := filepath.Join(f.state, "request_1.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]json.RawMessage
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	delete(record, "delivered")
	if err := os.WriteFile(path, mustJSON(t, record), 0600); err != nil {
		t.Fatal(err)
	}
	f.restart()
	got, err := f.WaitRequests(t.Context(), []string{"request_1"}, bundleOwner, false, WaitOptions{})
	if err != nil || got.AckID != "" || got.Reply != "Reply of request_1" {
		t.Fatalf("history: %+v, %v", got, err)
	}
	f.requireBlocks(bundleOwner, "")
}

func TestTargetedResultAckAfterClosingLastWorker(t *testing.T) {
	t.Parallel()
	f := newBundleFixture(t, "request_1")
	if err := f.CloseOwnedWorker(t.Context(), "worker_a", bundleOwner); err != nil {
		t.Fatal(err)
	}
	f.restart()
	got, err := f.WaitRequests(t.Context(), []string{"request_1"}, bundleOwner, false, WaitOptions{})
	if err != nil || !got.WorkerClosed || got.AckID == "" {
		t.Fatalf("archived request: %+v, %v", got, err)
	}
	bundle := f.wait(bundleOwner, "")
	requireBundle(t, bundle, false, "request_1")
	for _, id := range []string{got.AckID, bundle.ID, got.AckID} {
		if err := f.AckDelivery(bundleOwner, false, id); err != nil {
			t.Fatal(err)
		}
	}
	f.restart()
	if _, err := f.WaitAnyBundle(t.Context(), bundleOwner, "", 0); !errors.Is(err, ErrNoOwnedWorkers) {
		t.Fatalf("after last ack: %v", err)
	}
	if !f.delivered("request_1") {
		t.Fatal("archived delivery lost")
	}
}

func TestBundleAckBeforeTargetedAckStillConfirmsOtherEvents(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("done", bundleOwner, runLabel)
	f.finishNow("done", "request_done")
	f.addWorker("stalled", bundleOwner, "other-run")
	f.stall(f.work("stalled", "request_stalled"))
	ids := []string{"request_done", "request_stalled"}
	wait := func() RequestStatus {
		t.Helper()
		status, err := f.WaitRequests(t.Context(), ids, bundleOwner, false, WaitOptions{Stalls: true})
		if err != nil {
			t.Fatal(err)
		}
		return status
	}
	first := wait()
	if first.AckID == "" || len(first.AlsoStalled) != 1 {
		t.Fatalf("targeted wait did not include both events: %+v", first)
	}
	bundle, err := f.WaitRun(t.Context(), bundleOwner, false, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true})
	if err != nil || bundle.BundleID == "" || len(bundle.Entries) != 1 || bundle.Entries[0].RequestID != "request_done" {
		t.Fatalf("run bundle = %+v, %v", bundle, err)
	}
	if err := f.AckDelivery(bundleOwner, false, bundle.BundleID); err != nil || !f.delivered("request_done") {
		t.Fatalf("bundle did not deliver the result: %v", err)
	}
	if current := wait(); len(current.AlsoStalled) != 1 || current.AckID == "" {
		t.Fatalf("bundle ack consumed the other run's stall: %+v", current)
	}
	if err := f.AckDelivery(bundleOwner, false, first.AckID); err != nil {
		t.Fatal(err)
	}
	if current := wait(); current.AckID != "" || len(current.AlsoStalled) != 0 || !f.delivered("request_done") {
		t.Fatalf("late overlapping ack did not confirm the remaining stall: %+v", current)
	}
}
